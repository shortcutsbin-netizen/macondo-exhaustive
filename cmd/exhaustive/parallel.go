package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const dispatchWindowFactor = 4

type Options struct {
	LogFrequency          int64
	CheckpointFile        string
	CheckpointEvery       int64
	MaxDepth              int
	OutDir                string
	MaxWinningPaths       int64
	MaxDecisionStats      int64
	MaxDivergences        int64
	StopAfterWins         int64
	StopAfterWinsRelative bool
	Workers               int
	Strategy              string
	Lexicon               string
	LetterDist            string
	CustomDist            bool
	AllowIncomplete       bool
	ExchangeMin           int
	OppCacheMB            int
	AllowDrainedListing   bool
	NoDecisionStats       bool
	PosPath               string
	VisualizeAuto         bool
	VisualizeOffer        bool
}

type counters struct {
	Nodes         int64 `json:"nodes"`
	Terminals     int64 `json:"terminals"`
	Wins          int64 `json:"wins"`
	StrictLosses  int64 `json:"strict_losses"`
	Draws         int64 `json:"draws"`
	StatsEligible int64 `json:"stats_eligible"`
	Divergences   int64 `json:"divergences"`
	SumTermPlies  int64 `json:"sum_term_plies"`
	SumWinPlies   int64 `json:"sum_win_plies"`
	MinWinPlies   int64 `json:"min_win_plies"`
	MaxWinPlies   int64 `json:"max_win_plies"`
	MinWinMargin  int64 `json:"min_win_margin"`
	MaxWinMargin  int64 `json:"max_win_margin"`
	PlayerNodes   int64 `json:"player_nodes"`
	PlayerMoves   int64 `json:"player_moves"`
}

type splitInfo struct {
	hasPrefix   bool
	prefixDesc  string
	taskCount   int
	taskDescs   []string
	baseDepth   int
	trivial     bool
	trivialWin  bool
	trivialDraw bool
	trivialPS   int
	trivialOS   int
	trivialHist []string
}

type coordinator struct {
	opts                         Options
	pos                          *Position
	posHash                      string
	split                        splitInfo
	workers                      []*worker
	stopFlag                     atomic.Bool
	interrupted                  atomic.Bool
	truncated                    atomic.Bool
	firstErr                     atomic.Value
	completed                    atomic.Int64
	displayDepth                 atomic.Int64
	wpListed, dsListed, dvListed atomic.Int64
	checkpointDue                atomic.Bool
	results                      chan *taskResult
	frontier                     int
	pending                      map[int]*taskResult
	agg                          counters
	resumeBase                   counters
	rootTallies                  []childStat
	sample                       []Divergence
	wpFinal, dsFinal, dvFinal    *blockWriter
	wpMarked, dsMarked, dvMarked bool
	wpBytesSaved                 int64
	dsBytesSaved                 int64
	dvBytesSaved                 int64
	rootWeights                  []float64
	taskOrder                    []int32
	dispatchMu                   sync.Mutex
	dispatchCond                 *sync.Cond
	dispatchFrontier             int
	dispatchWindow               int
	unclaimed                    int
	scanStart                    int
	stopWins                     int64
	totalWeight                  float64
	doneWeightBits               atomic.Uint64
	statsMu                      sync.Mutex
	completedStats               []completedStat
	ewmaRate                     float64
	prevLogNodes                 int64
	prevLogTime                  time.Time
	startTime                    time.Time
	elapsedPrior                 time.Duration
	lastLogTime                  time.Time
	lastCheckpointAt             int64
	taskDigits                   int
}

// newCoordinator wires up the shared search state for a run
func newCoordinator(pos *Position, posHash string, opts Options) *coordinator {
	co := &coordinator{opts: opts, pos: pos, posHash: posHash, pending: map[int]*taskResult{}}
	co.dispatchCond = sync.NewCond(&co.dispatchMu)
	return co
}

// computeSplit builds the first engine, finds the split node, and records its canonical child list
func (co *coordinator) computeSplit(eng *Engine) error {
	g := eng.g
	if g.Playing() == pbGameOver() {
		co.recordTrivial(nil)
		return nil
	}
	baseDepth := 0
	if !co.pos.PlayerToMove {
		pre := &level{}
		eng.generateOpponentNode(pre)
		rm := &pre.rated[0]
		co.split.hasPrefix = true
		co.split.prefixDesc = "O: " + eng.desc(rm)
		if err := g.PlayMove(rm.M, false, 0); err != nil {
			return fmt.Errorf("playing opponent's opening move: %w", err)
		}
		if g.Playing() == pbGameOver() {
			co.recordTrivial([]string{co.split.prefixDesc})
			g.UnplayLastMove()
			return nil
		}
		baseDepth = 1
	}
	splitLvl := &level{}
	eng.generatePlayerNode(splitLvl)
	co.split.baseDepth = baseDepth
	co.split.taskCount = splitLvl.n
	co.split.taskDescs = make([]string, splitLvl.n)
	for i := 0; i < splitLvl.n; i++ {
		co.split.taskDescs[i] = eng.desc(&splitLvl.rated[i])
	}
	co.rootTallies = make([]childStat, co.split.taskCount)
	co.taskDigits = len(fmt.Sprintf("%d", co.split.taskCount))
	if co.split.hasPrefix {
		g.UnplayLastMove()
	}
	return nil
}

// recordTrivial captures a position that is already game over before any player decision exists
func (co *coordinator) recordTrivial(hist []string) {
	g := co.workers[0].eng.g
	co.split.trivial = true
	co.split.trivialPS = g.PointsFor(playerIdx)
	co.split.trivialOS = g.PointsFor(opponentIdx)
	co.split.trivialWin = co.split.trivialPS > co.split.trivialOS
	co.split.trivialDraw = co.split.trivialPS == co.split.trivialOS
	co.split.trivialHist = hist
}

type completedStat struct {
	weight float64
	nodes  int64
}

// addDoneWeight atomically accumulates the weight of a fully completed first move into the progress numerator
func (co *coordinator) addDoneWeight(w float64) {
	for {
		old := co.doneWeightBits.Load()
		nw := math.Float64bits(math.Float64frombits(old) + w)
		if co.doneWeightBits.CompareAndSwap(old, nw) {
			return
		}
	}
}

// recordCompleted remembers a completed first move's weight and node count for the evidence based time estimate
func (co *coordinator) recordCompleted(weight float64, nodes int64) {
	co.statsMu.Lock()
	co.completedStats = append(co.completedStats, completedStat{weight: weight, nodes: nodes})
	co.statsMu.Unlock()
}

// probeRootWeights estimates each first move's subtree size with a shallow deterministic probe so progress and eta reflect real work rather than a flat per move count; estimates only, search behavior is untouched
func (co *coordinator) probeRootWeights(eng *Engine) error {
	n := co.split.taskCount
	co.rootWeights = make([]float64, n)
	g := eng.g
	if co.split.hasPrefix {
		pre := &level{}
		eng.generateOpponentNode(pre)
		if err := g.PlayMove(pre.rated[pre.chosen].M, false, 0); err != nil {
			return fmt.Errorf("probing first moves: %w", err)
		}
		defer g.UnplayLastMove()
	}
	roots := &level{}
	eng.generatePlayerNode(roots)
	if roots.n != n {
		return fmt.Errorf("probe regeneration mismatch: %d roots, expected %d", roots.n, n)
	}
	reply := &level{}
	grand := &level{}
	for i := 0; i < n; i++ {
		w := 1.0
		if err := g.PlayMove(roots.rated[i].M, false, 0); err != nil {
			return fmt.Errorf("probing first move %d: %w", i, err)
		}
		if g.Playing() != pbGameOver() {
			eng.generateOpponentNode(reply)
			if err := g.PlayMove(reply.rated[reply.chosen].M, false, 0); err != nil {
				g.UnplayLastMove()
				return fmt.Errorf("probing reply to first move %d: %w", i, err)
			}
			if g.Playing() != pbGameOver() {
				eng.generatePlayerNode(grand)
				if grand.n > 1 {
					w = float64(grand.n)
				}
			}
			g.UnplayLastMove()
		}
		g.UnplayLastMove()
		co.rootWeights[i] = w
		co.totalWeight += w
	}
	return nil
}

// run executes the full parallel search from setup through final reports
func (co *coordinator) run(resume bool) error {
	nWorkers := co.opts.Workers
	if nWorkers <= 0 {
		nWorkers = runtime.NumCPU()
	}
	effDist := co.opts.LetterDist
	if co.opts.CustomDist {
		name, cleanup, err := prepareCustomDistribution(co.pos, co.opts.LetterDist)
		if err != nil {
			return err
		}
		defer cleanup()
		effDist = name
	}
	eng0, err := newEngine(co.pos, co.opts.Lexicon, effDist, co.opts.Strategy, co.opts.AllowIncomplete, co.opts.ExchangeMin, co.opts.MaxDepth, co.opts.OppCacheMB)
	if err != nil {
		return err
	}
	co.workers = []*worker{{id: 0, eng: eng0, co: co}}
	if err := co.computeSplit(eng0); err != nil {
		return err
	}
	if co.split.trivial {
		co.startTime = time.Now()
		return co.finishTrivial()
	}
	if nWorkers > co.split.taskCount {
		nWorkers = co.split.taskCount
	}
	if err := co.probeRootWeights(eng0); err != nil {
		return err
	}
	if resume {
		if err := co.loadCheckpoint(); err != nil {
			return err
		}
		dw := 0.0
		for i := 0; i < co.frontier && i < len(co.rootWeights); i++ {
			dw += co.rootWeights[i]
		}
		co.doneWeightBits.Store(math.Float64bits(dw))
		fmt.Fprintf(os.Stderr, "%s resuming from checkpoint: %d/%d root moves complete, %d nodes, %d winning so far\n", logPrefix(codeYellow), co.frontier, co.split.taskCount, co.resumeBase.Nodes, co.resumeBase.Wins)
	}
	co.resolveStopWins(resume)
	co.buildTaskOrder()
	co.initDispatch(nWorkers)
	co.completed.Store(int64(co.frontier))
	if err := co.openFinalWriters(resume); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(co.opts.OutDir, "tmp"), 0o755); err != nil {
		return err
	}
	for i := 1; i < nWorkers; i++ {
		eng, err := newEngine(co.pos, co.opts.Lexicon, effDist, co.opts.Strategy, co.opts.AllowIncomplete, co.opts.ExchangeMin, co.opts.MaxDepth, co.opts.OppCacheMB)
		if err != nil {
			return err
		}
		co.workers = append(co.workers, &worker{id: i, eng: eng, co: co})
	}
	for _, w := range co.workers {
		if err := w.prepareWorker(); err != nil {
			return err
		}
	}
	co.results = make(chan *taskResult, nWorkers*2)
	co.startTime = time.Now()
	co.lastLogTime = co.startTime
	fmt.Fprintf(os.Stderr, "%s search started: %d root moves across %d workers\n", logPrefix(codeCyan), co.split.taskCount, nWorkers)
	if co.opts.LogFrequency > 0 {
		fmt.Fprintf(os.Stderr, "%s reporting back every %d seconds\n", logPrefix(codeCyan), co.opts.LogFrequency)
	}
	stopMonitor := make(chan struct{})
	go co.monitor(stopMonitor)
	var wg sync.WaitGroup
	for _, w := range co.workers {
		wg.Add(1)
		go func(w *worker) {
			defer wg.Done()
			co.workerLoop(w)
		}(w)
	}
	go func() {
		wg.Wait()
		close(co.results)
	}()
	if err := co.mergeLoop(); err != nil {
		close(stopMonitor)
		return err
	}
	close(stopMonitor)
	if v := co.firstErr.Load(); v != nil {
		return v.(error)
	}
	return co.finish()
}

// buildTaskOrder schedules the remaining first moves largest first so a giant subtree cannot strand the run's tail
func (co *coordinator) buildTaskOrder() {
	co.taskOrder = co.taskOrder[:0]
	for i := co.frontier; i < co.split.taskCount; i++ {
		co.taskOrder = append(co.taskOrder, int32(i))
	}
	slices.SortStableFunc(co.taskOrder, func(a, b int32) int {
		wa, wb := co.rootWeights[a], co.rootWeights[b]
		if wa != wb {
			if wa > wb {
				return -1
			}
			return 1
		}
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})
}

// initDispatch sizes the dispatch window and prepares the shared claim state for the worker pool
func (co *coordinator) initDispatch(nWorkers int) {
	co.dispatchWindow = dispatchWindowFactor * nWorkers
	if co.dispatchWindow < 1 {
		co.dispatchWindow = 1
	}
	co.dispatchFrontier = co.frontier
	co.unclaimed = len(co.taskOrder)
	co.scanStart = 0
}

// acquireTask claims the heaviest first move within one window of the merge frontier, waiting when everything left lies beyond it
func (co *coordinator) acquireTask() (int, bool) {
	co.dispatchMu.Lock()
	defer co.dispatchMu.Unlock()
	for {
		if co.stopFlag.Load() || co.unclaimed == 0 {
			return 0, false
		}
		for co.scanStart < len(co.taskOrder) && co.taskOrder[co.scanStart] < 0 {
			co.scanStart++
		}
		limit := co.dispatchFrontier + co.dispatchWindow
		pick := -1
		for i := co.scanStart; i < len(co.taskOrder); i++ {
			r := int(co.taskOrder[i])
			if r < 0 {
				continue
			}
			if r == co.dispatchFrontier {
				pick = i
				break
			}
			if pick < 0 && r < limit {
				pick = i
			}
		}
		if pick >= 0 {
			r := int(co.taskOrder[pick])
			co.taskOrder[pick] = -1
			co.unclaimed--
			return r, true
		}
		co.dispatchCond.Wait()
	}
}

// advanceFrontier records the newly merged frontier and releases workers waiting for the window to move
func (co *coordinator) advanceFrontier(next int) {
	co.frontier = next
	co.dispatchMu.Lock()
	co.dispatchFrontier = next
	co.dispatchCond.Broadcast()
	co.dispatchMu.Unlock()
}

// wakeDispatch releases waiting workers so they can re-check for eligible work or for a stop
func (co *coordinator) wakeDispatch() {
	co.dispatchMu.Lock()
	co.dispatchCond.Broadcast()
	co.dispatchMu.Unlock()
}

// resolveStopWins fixes this run's winning path stop threshold, lifting it above the resumed baseline when the request is relative or has already been met
func (co *coordinator) resolveStopWins(resume bool) {
	co.stopWins = co.opts.StopAfterWins
	if co.opts.StopAfterWins <= 0 || !resume || co.resumeBase.Wins <= 0 {
		return
	}
	if co.opts.StopAfterWinsRelative {
		co.stopWins = co.resumeBase.Wins + co.opts.StopAfterWins
		fmt.Fprintf(os.Stderr, "%s -stop-after-wins is relative: stopping at %d winning paths (%d resumed plus %d more this run)\n", logPrefix(codeCyan), co.stopWins, co.resumeBase.Wins, co.opts.StopAfterWins)
		return
	}
	if co.resumeBase.Wins >= co.opts.StopAfterWins {
		co.stopWins = co.resumeBase.Wins + co.opts.StopAfterWins
		fmt.Fprintf(os.Stderr, "%s -stop-after-wins %d counts the %d winning paths already resumed from the checkpoint, so this run would stop before doing any work; raising the threshold to %d for this run (pass -stop-after-wins +%d to ask for that directly)\n", logPrefix(codeYellow), co.opts.StopAfterWins, co.resumeBase.Wins, co.stopWins, co.opts.StopAfterWins)
	}
}

// workerLoop searches claimed root moves until no eligible work remains or a stop is requested
func (co *coordinator) workerLoop(w *worker) {
	defer w.flushCounters()
	for {
		r, ok := co.acquireTask()
		if !ok {
			return
		}
		res, err := w.runTask(r)
		if err != nil {
			if !errors.Is(err, errStopped) {
				co.firstErr.CompareAndSwap(nil, err)
				co.stopFlag.Store(true)
			}
			co.wakeDispatch()
			return
		}
		co.completed.Add(1)
		if r < len(co.rootWeights) {
			co.addDoneWeight(co.rootWeights[r])
			co.recordCompleted(co.rootWeights[r], res.nodes)
		}
		co.results <- res
	}
}

// mergeLoop receives finished subtrees and merges them into the final outputs in canonical root order
func (co *coordinator) mergeLoop() error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	open := true
	for open {
		select {
		case res, ok := <-co.results:
			if !ok {
				open = false
				break
			}
			co.pending[res.rootIdx] = res
			for {
				next, ok := co.pending[co.frontier]
				if !ok {
					break
				}
				delete(co.pending, co.frontier)
				if err := co.mergeOne(next); err != nil {
					return err
				}
			}
		case <-ticker.C:
			co.wakeDispatch()
		}
		if co.checkpointDue.Swap(false) {
			if err := co.writeCheckpoint(); err != nil {
				return err
			}
		}
	}
	if co.stopFlag.Load() {
		if err := co.writeCheckpoint(); err != nil {
			return err
		}
	}
	return nil
}

// mergeOne folds one completed root subtree into the aggregates and appends its capped block streams
func (co *coordinator) mergeOne(res *taskResult) error {
	winsBefore := co.agg.Wins
	divsBefore := co.agg.Divergences
	co.agg.Nodes += res.nodes
	co.agg.Terminals += res.terminals
	co.agg.Wins += res.wins
	co.agg.StrictLosses += res.strictLosses
	co.agg.Draws += res.draws
	co.agg.StatsEligible += res.statsEligible
	co.agg.Divergences += res.divergences
	co.agg.SumTermPlies += res.sumTermPlies
	co.agg.SumWinPlies += res.sumWinPlies
	co.agg.PlayerNodes += res.playerNodes
	co.agg.PlayerMoves += res.playerMovesSum
	if res.minWinPlies > 0 && (co.agg.MinWinPlies == 0 || res.minWinPlies < co.agg.MinWinPlies) {
		co.agg.MinWinPlies = res.minWinPlies
	}
	if res.maxWinPlies > co.agg.MaxWinPlies {
		co.agg.MaxWinPlies = res.maxWinPlies
	}
	if res.minWinMargin > 0 && (co.agg.MinWinMargin == 0 || res.minWinMargin < co.agg.MinWinMargin) {
		co.agg.MinWinMargin = res.minWinMargin
	}
	if res.maxWinMargin > co.agg.MaxWinMargin {
		co.agg.MaxWinMargin = res.maxWinMargin
	}
	co.rootTallies[res.rootIdx] = childStat{Desc: co.split.taskDescs[res.rootIdx], Wins: res.wins, Losses: res.losses}
	for _, d := range res.divSample {
		if len(co.sample) >= divergenceSampleMax {
			break
		}
		co.sample = append(co.sample, d)
	}
	if d := res.maxDepth + co.split.baseDepth + 1; int64(d) > co.displayDepth.Load() {
		co.displayDepth.Store(int64(d))
	}
	if err := co.mergeTemp(res.wpTemp, co.wpFinal, &co.wpListed, co.opts.MaxWinningPaths, &co.wpMarked, winsBefore, co.agg.Wins, "Winning Path #%d", "further winning paths suppressed (raise -max-winning-paths to list more; counting continues exactly)"); err != nil {
		return err
	}
	if err := co.mergeTemp(res.dsTemp, co.dsFinal, &co.dsListed, co.opts.MaxDecisionStats, &co.dsMarked, 0, co.agg.StatsEligible, "", "further decision-stats blocks suppressed (raise -max-decision-stats to list more; counting continues exactly)"); err != nil {
		return err
	}
	if err := co.mergeTemp(res.dvTemp, co.dvFinal, &co.dvListed, co.opts.MaxDivergences, &co.dvMarked, divsBefore, co.agg.Divergences, "Divergence #%d — position after:", "further divergence records suppressed (raise -max-divergences to list more; counting continues exactly)"); err != nil {
		return err
	}
	co.advanceFrontier(res.rootIdx + 1)
	return nil
}

// mergeTemp streams one task temp file into a final output replacing sentinels with true global numbering, then marks the stream from exact counts if this task carried it past its cap
func (co *coordinator) mergeTemp(tempPath string, final *blockWriter, listed *atomic.Int64, capN int64, marked *bool, ordinalBase, total int64, headerFmt, markerMsg string) error {
	if tempPath != "" {
		ordinal := ordinalBase
		err := final.mergeTempFile(tempPath, func() (string, bool) {
			ordinal++
			if capN != 0 && listed.Load() >= capN {
				return "", false
			}
			listed.Add(1)
			if headerFmt == "" {
				return "", true
			}
			return fmt.Sprintf(headerFmt, ordinal), true
		})
		if err != nil {
			return err
		}
		if err := os.Remove(tempPath); err != nil {
			return err
		}
	}
	if capN != 0 && !*marked && total > capN {
		final.marker(markerMsg)
		*marked = true
	}
	return nil
}

// monitor periodically aggregates worker counters, prints progress, and triggers checkpoints and win based stops
func (co *coordinator) monitor(stop chan struct{}) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		c := co.liveCounters()
		if co.stopWins > 0 && c.Wins >= co.stopWins && !co.stopFlag.Load() {
			co.truncated.Store(true)
			co.stopFlag.Store(true)
			co.wakeDispatch()
			fmt.Fprintf(os.Stderr, "%s reached %d winning paths (-stop-after-wins %d); stopping workers\n", logPrefix(codeGreen), c.Wins, co.stopWins)
		}
		if co.opts.CheckpointEvery > 0 && c.Nodes-co.lastCheckpointAt >= co.opts.CheckpointEvery {
			co.lastCheckpointAt = c.Nodes
			co.checkpointDue.Store(true)
		}
		if co.opts.LogFrequency > 0 && time.Since(co.lastLogTime) >= time.Duration(co.opts.LogFrequency)*time.Second {
			co.lastLogTime = time.Now()
			co.printProgress(c)
		}
	}
}

// liveCounters sums the resumed baseline with every worker's atomic counters for display purposes
func (co *coordinator) liveCounters() counters {
	c := co.resumeBase
	for _, w := range co.workers {
		c.Nodes += w.nodes.Load()
		c.Terminals += w.terminals.Load()
		c.Wins += w.wins.Load()
		c.StrictLosses += w.strictLoss.Load()
		c.Draws += w.draws.Load()
	}
	return c
}

// progressFraction estimates overall completion from finished root moves plus in flight subtree shares
func (co *coordinator) progressFraction() float64 {
	if co.totalWeight <= 0 {
		return 0
	}
	done := math.Float64frombits(co.doneWeightBits.Load())
	for _, w := range co.workers {
		s := math.Float64frombits(w.shareBits.Load())
		if s > 0 {
			if r := w.currentRoot.Load(); r >= 0 && int(r) < len(co.rootWeights) {
				done += s * co.rootWeights[r]
			}
		}
	}
	f := done / co.totalWeight
	if f > 1 {
		return 1
	}
	return f
}

// printProgress emits one aligned progress line with the estimated time remaining
func (co *coordinator) printProgress(c counters) {
	el := co.elapsed()
	secs := el.Seconds()
	if secs <= 0 {
		secs = 0.001
	}
	p := co.progressFraction()
	instRate := float64(c.Nodes) / secs
	now := time.Now()
	if !co.prevLogTime.IsZero() {
		if dt := now.Sub(co.prevLogTime).Seconds(); dt > 0.5 {
			if ir := float64(c.Nodes-co.prevLogNodes) / dt; ir >= 0 {
				instRate = ir
			}
		}
	}
	co.prevLogTime = now
	co.prevLogNodes = c.Nodes
	if co.ewmaRate <= 0 {
		co.ewmaRate = instRate
	} else {
		co.ewmaRate = 0.5*co.ewmaRate + 0.5*instRate
	}
	eta := "--"
	if p >= 0.9999 {
		eta = "0s"
	} else if p > 0.0001 && co.ewmaRate > 0 {
		remain := float64(c.Nodes) * (1 - p) / p
		co.statsMu.Lock()
		if len(co.completedStats) >= 25 {
			ratios := make([]float64, 0, len(co.completedStats))
			for _, cs := range co.completedStats {
				if cs.weight > 0 {
					ratios = append(ratios, float64(cs.nodes)/cs.weight)
				}
			}
			sort.Float64s(ratios)
			med := ratios[len(ratios)/2]
			remain = 0.5*remain + 0.5*med*co.totalWeight*(1-p)
		}
		co.statsMu.Unlock()
		eta = compactDuration(time.Duration(remain / co.ewmaRate * float64(time.Second)))
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	winPct := 0.0
	if c.Terminals > 0 {
		winPct = float64(c.Wins) / float64(c.Terminals) * 100.0
	}
	fmt.Fprintf(os.Stderr, "%s nodes %14d | %8.3f%% | eta %9s | roots %*d/%d | elapsed %9s | %9.0f n/s | %9.0f now | terminals %14d | wins %14d | win %6.2f%% | depth %3d | mem %5dMB\n",
		logPrefix(codeOrange), c.Nodes, p*100.0, eta, co.taskDigits, co.completed.Load(), co.split.taskCount, compactDuration(el), float64(c.Nodes)/secs, instRate, c.Terminals, c.Wins, winPct, co.displayDepth.Load(), ms.HeapAlloc/(1<<20))
}

// elapsed returns total run time including any time restored from a checkpoint
func (co *coordinator) elapsed() time.Duration {
	return co.elapsedPrior + time.Since(co.startTime)
}

// compactDuration formats a duration as a short fixed vocabulary string for log alignment
func compactDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// requestInterrupt flags a user interrupt so workers stop and a checkpoint is written
func (co *coordinator) requestInterrupt() {
	co.interrupted.Store(true)
	co.stopFlag.Store(true)
	co.wakeDispatch()
}

// openFinalWriters opens the three final block streams truncating on fresh runs and appending on resume
func (co *coordinator) openFinalWriters(resume bool) error {
	paths := co.finalPaths()
	sizes := []int64{co.wpBytesSaved, co.dsBytesSaved, co.dvBytesSaved}
	writers := []**blockWriter{&co.wpFinal, &co.dsFinal, &co.dvFinal}
	drainable := []bool{co.opts.AllowDrainedListing, false, false}
	skipped := []bool{false, co.opts.NoDecisionStats, false}
	for i := range paths {
		if skipped[i] {
			*writers[i] = newDiscardWriter()
			continue
		}
		if resume {
			if err := truncateOutput(paths[i], sizes[i], drainable[i]); err != nil {
				return err
			}
		}
		bw, err := newBlockWriter(paths[i], resume)
		if err != nil {
			return err
		}
		*writers[i] = bw
	}
	return nil
}

// finalPaths returns the three final block stream file paths in canonical order
func (co *coordinator) finalPaths() []string {
	return []string{filepath.Join(co.opts.OutDir, "winning_paths.txt"), filepath.Join(co.opts.OutDir, "decision_stats.txt"), filepath.Join(co.opts.OutDir, "divergences.txt")}
}

// finish completes a fully explored search with the split node reports and the final summaries
func (co *coordinator) finish() error {
	if !co.interrupted.Load() && !co.truncated.Load() {
		if err := co.appendSplitNodeReports(); err != nil {
			return err
		}
	}
	for _, bw := range []*blockWriter{co.wpFinal, co.dsFinal, co.dvFinal} {
		if err := bw.close(); err != nil {
			return err
		}
	}
	os.RemoveAll(filepath.Join(co.opts.OutDir, "tmp"))
	if co.opts.OppCacheMB > 0 {
		var hits, looks int64
		for _, wk := range co.workers {
			if wk.eng != nil && wk.eng.oppCache != nil {
				hits += wk.eng.oppCache.hits
				looks += wk.eng.oppCache.lookups
			}
		}
		if looks > 0 {
			fmt.Fprintf(os.Stderr, "%s opponent reply cache: %d hits / %d lookups (%.1f%%)\n", logPrefix(codeGray), hits, looks, float64(hits)/float64(looks)*100.0)
		}
	}
	if co.interrupted.Load() {
		if err := co.writeFinalReports(); err != nil {
			fmt.Fprintf(os.Stderr, "%s writing reports for the interrupted run: %v\n", logPrefix(codeRed), err)
		}
		fmt.Fprintf(os.Stderr, "%s interrupted; INCOMPLETE reports written to %s; checkpoint kept (resume with -resume)\n", logPrefix(codeRed), co.opts.OutDir)
		return errInterrupted
	}
	if err := co.writeFinalReports(); err != nil {
		return err
	}
	if co.truncated.Load() {
		fmt.Fprintf(os.Stderr, "%s stopped after %d winning paths; TRUNCATED reports written to %s; checkpoint kept for -resume\n", logPrefix(codeGreen), co.liveCounters().Wins, co.opts.OutDir)
		co.offerVisualization()
		return nil
	}
	fmt.Fprintf(os.Stderr, "%s search complete; reports written to %s\n", logPrefix(codeGreen), co.opts.OutDir)
	if co.opts.CheckpointFile != "" {
		if _, err := os.Stat(co.opts.CheckpointFile); err == nil {
			os.Remove(co.opts.CheckpointFile)
		}
	}
	co.offerVisualization()
	return nil
}

// appendSplitNodeReports emits the first player decision node's own stats block and divergence record last in canonical post order
func (co *coordinator) appendSplitNodeReports() error {
	if co.agg.Wins == 0 {
		return nil
	}
	co.agg.StatsEligible++
	hist := []string{}
	if co.split.hasPrefix {
		hist = []string{co.split.prefixDesc}
	}
	if co.opts.MaxDecisionStats == 0 || co.dsListed.Load() < co.opts.MaxDecisionStats {
		co.dsListed.Add(1)
		if err := co.dsFinal.finalDecisionStats(hist, co.rootTallies); err != nil {
			return err
		}
	} else if !co.dsMarked {
		co.dsFinal.marker("further decision-stats blocks suppressed (raise -max-decision-stats to list more; counting continues exactly)")
		co.dsMarked = true
	}
	var winning []childStat
	for _, c := range co.rootTallies {
		if c.Wins > 0 {
			winning = append(winning, c)
		}
	}
	if len(winning) < 2 {
		return nil
	}
	co.agg.Divergences++
	if co.opts.MaxDivergences == 0 || co.dvListed.Load() < co.opts.MaxDivergences {
		co.dvListed.Add(1)
		if err := co.dvFinal.finalDivergence(co.agg.Divergences, hist, winning); err != nil {
			return err
		}
	} else if !co.dvMarked {
		co.dvFinal.marker("further divergence records suppressed (raise -max-divergences to list more; counting continues exactly)")
		co.dvMarked = true
	}
	if len(co.sample) < divergenceSampleMax {
		co.sample = append(co.sample, Divergence{History: hist, Winning: winning})
	}
	return nil
}

// finishTrivial reports a position that was already game over before any decision could be made
func (co *coordinator) finishTrivial() error {
	if err := co.openFinalWriters(false); err != nil {
		return err
	}
	co.agg.Nodes = 1
	co.agg.Terminals = 1
	if co.split.trivialWin {
		co.agg.Wins = 1
		co.wpListed.Add(1)
		if err := co.wpFinal.finalWinningPath(1, co.split.trivialHist, co.split.trivialPS, co.split.trivialOS); err != nil {
			return err
		}
	} else if co.split.trivialDraw {
		co.agg.Draws = 1
	} else {
		co.agg.StrictLosses = 1
	}
	for _, bw := range []*blockWriter{co.wpFinal, co.dsFinal, co.dvFinal} {
		if err := bw.close(); err != nil {
			return err
		}
	}
	if err := co.writeFinalReports(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s position is already game over; trivial reports written to %s\n", logPrefix(codeGreen), co.opts.OutDir)
	return nil
}