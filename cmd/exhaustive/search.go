package main

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sync/atomic"

	"github.com/domino14/word-golib/tilemapping"
)

const defaultMaxDepth = 128
const divergenceSampleMax = 25

var errStopped = errors.New("search stopped")
var errInterrupted = errors.New("search interrupted")
var singleNilDrawSet = [][]tilemapping.MachineLetter{nil}

type childStat struct {
	Desc   string `json:"desc"`
	Wins   int64  `json:"wins"`
	Losses int64  `json:"losses"`
}

type Divergence struct {
	History []string    `json:"history"`
	Winning []childStat `json:"winning"`
}

type taskResult struct {
	rootIdx                      int
	wins, losses                 int64
	nodes, terminals             int64
	strictLosses, draws          int64
	statsEligible, divergences   int64
	wpBlocks, dsBlocks, dvBlocks int64
	sumTermPlies, sumWinPlies    int64
	minWinPlies, maxWinPlies     int64
	minWinMargin, maxWinMargin   int64
	playerNodes, playerMovesSum  int64
	maxDepth                     int
	divSample                    []Divergence
	wpTemp, dsTemp, dvTemp       string
}

type worker struct {
	id             int
	eng            *Engine
	co             *coordinator
	levels         []*level
	splitLvl       level
	baseHistory    []string
	prefixDesc     string
	prefixLeave    tilemapping.MachineWord
	prefixReturns  []tilemapping.MachineLetter
	prefixDrawSets [][]tilemapping.MachineLetter
	splitCountsBuf []uint8
	nodes          atomic.Int64
	terminals      atomic.Int64
	wins           atomic.Int64
	strictLoss     atomic.Int64
	draws          atomic.Int64
	shareBits      atomic.Uint64
	currentRoot    atomic.Int64
	res            *taskResult
	wpw            *blockWriter
	dsw            *blockWriter
	dvw            *blockWriter
	taskShare      float64
	lNodes         int64
	lTerms         int64
	lWins          int64
	lLoss          int64
	lDraws         int64
	stride         int
}

// flushCounters publishes the batched local tallies to the shared atomics used for live display and stop checks
func (w *worker) flushCounters() {
	if w.lNodes != 0 {
		w.nodes.Add(w.lNodes)
		w.lNodes = 0
	}
	if w.lTerms != 0 {
		w.terminals.Add(w.lTerms)
		w.lTerms = 0
	}
	if w.lWins != 0 {
		w.wins.Add(w.lWins)
		w.lWins = 0
	}
	if w.lLoss != 0 {
		w.strictLoss.Add(w.lLoss)
		w.lLoss = 0
	}
	if w.lDraws != 0 {
		w.draws.Add(w.lDraws)
		w.lDraws = 0
	}
	w.shareBits.Store(math.Float64bits(w.taskShare))
}

// levelAt returns the pooled storage for a worker relative depth, growing the pool on first use
func (w *worker) levelAt(depth int) *level {
	for len(w.levels) <= depth {
		w.levels = append(w.levels, &level{})
	}
	return w.levels[depth]
}

// fillCounts copies parent bag counts into a pooled buffer applying drawn and returned tiles
func fillCounts(buf, parent []uint8, drawn, returned []tilemapping.MachineLetter) []uint8 {
	if cap(buf) < len(parent) {
		buf = make([]uint8, len(parent))
	} else {
		buf = buf[:len(parent)]
	}
	copy(buf, parent)
	for _, ml := range drawn {
		buf[ml]--
	}
	for _, ml := range returned {
		buf[ml.Unblank()]++
	}
	return buf
}

// prepareWorker replays the opponent's opening policy move if it moves first and generates the split node move list once
func (w *worker) prepareWorker() error {
	g := w.eng.g
	w.prefixDrawSets = singleNilDrawSet
	if w.co.split.hasPrefix {
		pre := &level{}
		w.eng.generateOpponentNode(pre)
		rm := &pre.rated[0]
		w.prefixDesc = "O: " + w.eng.desc(rm)
		w.prefixLeave = append(tilemapping.MachineWord(nil), rm.M.Leave()...)
		w.prefixReturns = append([]tilemapping.MachineLetter(nil), returnedTiles(rm)...)
		m := 0
		if w.eng.bagMode {
			m = drawCount(rm, bagRemaining(w.eng.initialBagCounts))
		}
		if err := g.PlayMove(rm.M, false, 0); err != nil {
			return fmt.Errorf("replaying opponent's opening move: %w", err)
		}
		if m > 0 {
			w.prefixDrawSets = enumerateDraws(w.eng.initialBagCounts, m)
		}
	}
	w.eng.generatePlayerNode(&w.splitLvl)
	if w.splitLvl.n != w.co.split.taskCount {
		return fmt.Errorf("split node regeneration mismatch: got %d children, coordinator expected %d", w.splitLvl.n, w.co.split.taskCount)
	}
	return nil
}

// runTask exhaustively explores every draw variant of one first move subtree and returns its combined results
func (w *worker) runTask(rootIdx int) (*taskResult, error) {
	res := &taskResult{rootIdx: rootIdx}
	w.res = res
	w.currentRoot.Store(int64(rootIdx))
	w.taskShare = 0
	w.flushCounters()
	defer w.flushCounters()
	nodes0, terms0 := w.nodes.Load(), w.terminals.Load()
	sl0, dr0 := w.strictLoss.Load(), w.draws.Load()
	g := w.eng.g
	rm := &w.splitLvl.rated[rootIdx]
	pvs := w.prefixDrawSets
	for _, pv := range pvs {
		if w.co.split.hasPrefix && len(pv) > 0 {
			if err := w.eng.setRackWithDraw(opponentIdx, w.prefixLeave, pv); err != nil {
				return nil, w.closeTemps(err)
			}
		}
		if w.eng.bagMode {
			w.splitCountsBuf = fillCounts(w.splitCountsBuf, w.eng.initialBagCounts, pv, w.prefixReturns)
		}
		if err := g.PlayMove(rm.M, false, 0); err != nil {
			return nil, w.closeTemps(fmt.Errorf("playing first move %s: %w", w.eng.desc(rm), err))
		}
		tvs := singleNilDrawSet
		if w.eng.bagMode {
			if m := drawCount(rm, bagRemaining(w.splitCountsBuf)); m > 0 {
				tvs = enumerateDraws(w.splitCountsBuf, m)
			}
		}
		sub := 1.0 / float64(len(pvs)*len(tvs))
		for _, tv := range tvs {
			if len(tv) > 0 {
				if err := w.eng.setRackWithDraw(playerIdx, rm.M.Leave(), tv); err != nil {
					g.UnplayLastMove()
					return nil, w.closeTemps(err)
				}
			}
			base := w.levelAt(0)
			if w.eng.bagMode {
				base.setBagCounts(w.splitCountsBuf, tv, returnedTiles(rm))
			}
			w.baseHistory = w.baseHistory[:0]
			if w.co.split.hasPrefix {
				w.baseHistory = append(w.baseHistory, w.prefixDesc+w.eng.drawAnnotation(pv))
			}
			w.baseHistory = append(w.baseHistory, "P: "+w.eng.desc(rm)+w.eng.drawAnnotation(tv))
			wn, ls, err := w.explore(sub, 0)
			if err != nil {
				g.UnplayLastMove()
				return nil, w.closeTemps(err)
			}
			res.wins += wn
			res.losses += ls
		}
		g.UnplayLastMove()
	}
	if err := w.closeTemps(nil); err != nil {
		return nil, err
	}
	w.flushCounters()
	res.nodes = w.nodes.Load() - nodes0
	res.terminals = w.terminals.Load() - terms0
	res.strictLosses = w.strictLoss.Load() - sl0
	res.draws = w.draws.Load() - dr0
	w.taskShare = 0
	w.shareBits.Store(0)
	return res, nil
}

// closeTemps closes any open per task temp writers, preserving the first error seen
func (w *worker) closeTemps(err error) error {
	for _, bw := range []**blockWriter{&w.wpw, &w.dsw, &w.dvw} {
		if *bw != nil {
			if cerr := (*bw).close(); cerr != nil && err == nil {
				err = cerr
			}
			*bw = nil
		}
	}
	return err
}

// explore recursively visits one game state, branching over every legal move and every possible tile draw
func (w *worker) explore(share float64, depth int) (int64, int64, error) {
	w.lNodes++
	w.stride++
	if w.stride >= 1024 {
		w.stride = 0
		w.flushCounters()
		if w.co.stopFlag.Load() {
			return 0, 0, errStopped
		}
	}
	if depth > w.res.maxDepth {
		w.res.maxDepth = depth
		if d := int64(depth + w.co.split.baseDepth + 1); d > w.co.displayDepth.Load() {
			w.co.displayDepth.Store(d)
		}
	}
	if depth > w.co.opts.MaxDepth {
		return 0, 0, fmt.Errorf("exceeded max depth %d; this should be impossible in a legal endgame", w.co.opts.MaxDepth)
	}
	g := w.eng.g
	if g.Playing() == pbGameOver() {
		w.lTerms++
		w.taskShare += share
		ps := g.PointsFor(playerIdx)
		osc := g.PointsFor(opponentIdx)
		plies := int64(depth + w.co.split.baseDepth + 1)
		w.res.sumTermPlies += plies
		if ps > osc {
			w.lWins++
			margin := int64(ps - osc)
			w.res.sumWinPlies += plies
			if w.res.minWinPlies == 0 || plies < w.res.minWinPlies {
				w.res.minWinPlies = plies
			}
			if plies > w.res.maxWinPlies {
				w.res.maxWinPlies = plies
			}
			if w.res.minWinMargin == 0 || margin < w.res.minWinMargin {
				w.res.minWinMargin = margin
			}
			if margin > w.res.maxWinMargin {
				w.res.maxWinMargin = margin
			}
			if err := w.emitWinningPath(depth, ps, osc); err != nil {
				return 0, 0, err
			}
			return 1, 0, nil
		}
		if ps == osc {
			w.lDraws++
		} else {
			w.lLoss++
		}
		return 0, 1, nil
	}
	lvl := w.levelAt(depth)
	isPlayer := g.PlayerOnTurn() == playerIdx
	lvl.isPlayer = isPlayer
	var childCount int
	if isPlayer {
		w.eng.generatePlayerNode(lvl)
		childCount = lvl.n
		w.res.playerNodes++
		w.res.playerMovesSum += int64(lvl.n)
	} else {
		w.eng.generateOpponentNode(lvl)
		childCount = 1
	}
	lvl.prepareTallies(childCount)
	childShare := share
	if isPlayer && childCount > 0 {
		childShare = share / float64(childCount)
	}
	parentRemaining := 0
	if w.eng.bagMode {
		parentRemaining = bagRemaining(lvl.bagCounts)
	}
	who := opponentIdx
	if isPlayer {
		who = playerIdx
	}
	for i := 0; i < childCount; i++ {
		lvl.childIdx = i
		rm := &lvl.rated[i]
		if !isPlayer {
			rm = &lvl.rated[lvl.chosen]
		}
		if err := g.PlayMove(rm.M, false, 0); err != nil {
			return 0, 0, fmt.Errorf("PlayMove(%s) failed: %w", w.eng.desc(rm), err)
		}
		tvs := singleNilDrawSet
		if w.eng.bagMode {
			if m := drawCount(rm, parentRemaining); m > 0 {
				tvs = lvl.drawSetsFor(m)
			}
		}
		sub := childShare / float64(len(tvs))
		child := w.levelAt(depth + 1)
		for _, tv := range tvs {
			if len(tv) > 0 {
				if err := w.eng.setRackWithDraw(who, rm.M.Leave(), tv); err != nil {
					g.UnplayLastMove()
					return 0, 0, err
				}
			}
			if w.eng.bagMode {
				child.setBagCounts(lvl.bagCounts, tv, returnedTiles(rm))
			}
			lvl.currentDraw = tv
			wn, ls, err := w.explore(sub, depth+1)
			if err != nil {
				g.UnplayLastMove()
				return 0, 0, err
			}
			lvl.perChildWins[i] += wn
			lvl.perChildLosses[i] += ls
			lvl.wins += wn
			lvl.losses += ls
		}
		g.UnplayLastMove()
	}
	if isPlayer && lvl.wins > 0 {
		if err := w.emitPlayerNodeReports(lvl, depth); err != nil {
			return 0, 0, err
		}
	}
	return lvl.wins, lvl.losses, nil
}

// buildHistory materializes the move history lines with draw annotations from the base prefix through the given depth
func (w *worker) buildHistory(depth int) []string {
	out := make([]string, 0, len(w.baseHistory)+depth)
	out = append(out, w.baseHistory...)
	for i := 0; i < depth; i++ {
		lvl := w.levels[i]
		rm := &lvl.rated[lvl.childIdx]
		prefix := "O: "
		if lvl.isPlayer {
			prefix = "P: "
		} else {
			rm = &lvl.rated[lvl.chosen]
		}
		out = append(out, prefix+w.eng.desc(rm)+w.eng.drawAnnotation(lvl.currentDraw))
	}
	return out
}

// emitWinningPath streams one winning path block to the task temp file within the listing caps
func (w *worker) emitWinningPath(depth int, ps, osc int) error {
	capWP := w.co.opts.MaxWinningPaths
	if capWP != 0 && (w.co.wpListed.Load() >= capWP || w.res.wpBlocks >= capWP) {
		return nil
	}
	bw, err := w.tempWriter(&w.wpw, &w.res.wpTemp, "wp")
	if err != nil {
		return err
	}
	w.res.wpBlocks++
	return bw.tempWinningPath(w.buildHistory(depth), ps, osc)
}

// emitPlayerNodeReports writes the decision stats block and divergence record for a completed winning player node
func (w *worker) emitPlayerNodeReports(lvl *level, depth int) error {
	w.res.statsEligible++
	capDS := w.co.opts.MaxDecisionStats
	if !w.co.opts.NoDecisionStats && (capDS == 0 || (w.co.dsListed.Load() < capDS && w.res.dsBlocks < capDS)) {
		bw, err := w.tempWriter(&w.dsw, &w.res.dsTemp, "ds")
		if err != nil {
			return err
		}
		w.res.dsBlocks++
		if err := bw.tempDecisionStats(w.buildHistory(depth), w.childStats(lvl)); err != nil {
			return err
		}
	}
	winningChildren := 0
	for i := 0; i < lvl.childCount; i++ {
		if lvl.perChildWins[i] > 0 {
			winningChildren++
		}
	}
	if winningChildren < 2 {
		return nil
	}
	w.res.divergences++
	capDV := w.co.opts.MaxDivergences
	needFull := capDV == 0 || (w.co.dvListed.Load() < capDV && w.res.dvBlocks < capDV)
	needSample := len(w.res.divSample) < divergenceSampleMax
	if !needFull && !needSample {
		return nil
	}
	winning := make([]childStat, 0, winningChildren)
	for i := 0; i < lvl.childCount; i++ {
		if lvl.perChildWins[i] > 0 {
			winning = append(winning, childStat{Desc: w.eng.desc(&lvl.rated[i]), Wins: lvl.perChildWins[i], Losses: lvl.perChildLosses[i]})
		}
	}
	hist := w.buildHistory(depth)
	if needFull {
		bw, err := w.tempWriter(&w.dvw, &w.res.dvTemp, "dv")
		if err != nil {
			return err
		}
		w.res.dvBlocks++
		if err := bw.tempDivergence(hist, winning); err != nil {
			return err
		}
	}
	if needSample {
		w.res.divSample = append(w.res.divSample, Divergence{History: hist, Winning: winning})
	}
	return nil
}

// childStats builds report rows for every child of a player node in canonical order
func (w *worker) childStats(lvl *level) []childStat {
	out := make([]childStat, lvl.childCount)
	for i := 0; i < lvl.childCount; i++ {
		out[i] = childStat{Desc: w.eng.desc(&lvl.rated[i]), Wins: lvl.perChildWins[i], Losses: lvl.perChildLosses[i]}
	}
	return out
}

// tempWriter lazily opens the per task temp file for one block stream
func (w *worker) tempWriter(slot **blockWriter, pathSlot *string, kind string) (*blockWriter, error) {
	if *slot != nil {
		return *slot, nil
	}
	path := filepath.Join(w.co.opts.OutDir, "tmp", fmt.Sprintf("%s_%06d.tmp", kind, w.res.rootIdx))
	bw, err := newBlockWriter(path, false)
	if err != nil {
		return nil, err
	}
	*slot = bw
	*pathSlot = path
	return bw, nil
}