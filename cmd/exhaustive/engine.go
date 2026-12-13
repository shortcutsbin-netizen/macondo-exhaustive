package main

import (
	"bytes"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/domino14/macondo/board"
	"github.com/domino14/macondo/config"
	"github.com/domino14/macondo/equity"
	"github.com/domino14/macondo/game"
	pb "github.com/domino14/macondo/gen/api/proto/macondo"
	"github.com/domino14/macondo/move"
	"github.com/domino14/macondo/movegen"
	"github.com/domino14/macondo/tinymove"
	"github.com/domino14/word-golib/kwg"
	"github.com/domino14/word-golib/tilemapping"
)

const (
	playerIdx   = 0
	opponentIdx = 1
)

var opponentStrategies = []string{"equity", "highscore", "leave", "endgame", "preendgame"}

type Engine struct {
	cfg              *config.Config
	rules            *game.GameRules
	g                *game.Game
	gen              *movegen.GordonGenerator
	alph             *tilemapping.TileMapping
	ld               *tilemapping.LetterDistribution
	bagMode          bool
	exchangeMin      int
	strategy         string
	calcs            []equity.EquityCalculator
	initialBagCounts []uint8
	smallMode        bool
	singleByte       bool
	letterByte       [64]byte
	oppCache         *oppCache
	wordA, wordB     [32]byte
}

type Rated struct {
	M                     *move.Move
	Score                 int
	Row, Col              int
	Vertical              bool
	IsPass                bool
	IsExchange            bool
	word, key, desc       string
	wordOK, keyOK, descOK bool
}

type level struct {
	moves          []move.Move
	rated          []Rated
	n              int
	isPlayer       bool
	chosen         int
	chosenMove     move.Move
	childCount     int
	childIdx       int
	wins, losses   int64
	perChildWins   []int64
	perChildLosses []int64
	bagCounts      []uint8
	currentDraw    []tilemapping.MachineLetter
	drawCache      [8][][]tilemapping.MachineLetter
	order          []int32
	ratedAlt       []Rated
	tileArena      []tilemapping.MachineLetter
	leaveArena     []tilemapping.MachineLetter
	scratchMove    move.Move
	oppTiles       [boardDim]tilemapping.MachineLetter
	oppLeave       [7]tilemapping.MachineLetter
	scratchTiles   [boardDim]tilemapping.MachineLetter
	scratchLeave   [7]tilemapping.MachineLetter
}

// prepareRated sizes the pooled rated slice for n generated moves
func (l *level) prepareRated(n int) {
	if cap(l.rated) < n {
		l.rated = make([]Rated, n, n+n/2+64)
	} else {
		l.rated = l.rated[:n]
	}
	l.n = n
}

// prepareMoves sizes the pooled move backing array for a player node's n moves
func (l *level) prepareMoves(n int) {
	if cap(l.moves) < n {
		l.moves = make([]move.Move, n, n+n/2+64)
	} else {
		l.moves = l.moves[:n]
	}
}

// prepareArenas sizes the pooled tile and leave backing stores for a node's decoded moves
func (l *level) prepareArenas(tiles, leaves int) {
	if cap(l.tileArena) < tiles {
		l.tileArena = make([]tilemapping.MachineLetter, tiles, tiles+tiles/2+64)
	} else {
		l.tileArena = l.tileArena[:tiles]
	}
	if cap(l.leaveArena) < leaves {
		l.leaveArena = make([]tilemapping.MachineLetter, leaves, leaves+leaves/2+64)
	} else {
		l.leaveArena = l.leaveArena[:leaves]
	}
}

// prepareTallies resets the per child accumulators and the draw enumeration cache for a fresh node
func (l *level) prepareTallies(childCount int) {
	l.childCount = childCount
	if cap(l.perChildWins) < childCount {
		l.perChildWins = make([]int64, childCount, childCount+64)
		l.perChildLosses = make([]int64, childCount, childCount+64)
	} else {
		l.perChildWins = l.perChildWins[:childCount]
		l.perChildLosses = l.perChildLosses[:childCount]
	}
	for i := range l.perChildWins {
		l.perChildWins[i] = 0
		l.perChildLosses[i] = 0
	}
	l.wins, l.losses = 0, 0
	l.childIdx = 0
	for i := range l.drawCache {
		l.drawCache[i] = nil
	}
}

// setBagCounts fills this level's pooled bag counts from a parent's counts minus drawn tiles plus returned tiles
func (l *level) setBagCounts(parent []uint8, drawn, returned []tilemapping.MachineLetter) {
	if cap(l.bagCounts) < len(parent) {
		l.bagCounts = make([]uint8, len(parent))
	} else {
		l.bagCounts = l.bagCounts[:len(parent)]
	}
	copy(l.bagCounts, parent)
	for _, ml := range drawn {
		l.bagCounts[ml]--
	}
	for _, ml := range returned {
		l.bagCounts[ml.Unblank()]++
	}
}

// drawSetsFor returns every distinct draw of m tiles from this node's bag, cached per node
func (l *level) drawSetsFor(m int) [][]tilemapping.MachineLetter {
	if l.drawCache[m] == nil {
		l.drawCache[m] = enumerateDraws(l.bagCounts, m)
	}
	return l.drawCache[m]
}

// enumerateDraws lists every distinct tile multiset of size m drawable from the given bag counts in a fixed order
func enumerateDraws(counts []uint8, m int) [][]tilemapping.MachineLetter {
	var out [][]tilemapping.MachineLetter
	cur := make([]tilemapping.MachineLetter, 0, m)
	var walk func(letter, remaining int)
	walk = func(letter, remaining int) {
		if remaining == 0 {
			out = append(out, append([]tilemapping.MachineLetter(nil), cur...))
			return
		}
		if letter >= len(counts) {
			return
		}
		take := int(counts[letter])
		if take > remaining {
			take = remaining
		}
		for k := take; k >= 0; k-- {
			for j := 0; j < k; j++ {
				cur = append(cur, tilemapping.MachineLetter(letter))
			}
			walk(letter+1, remaining-k)
			cur = cur[:len(cur)-k]
		}
	}
	walk(0, m)
	return out
}

// bagRemaining totals the tiles left in a bag counts table
func bagRemaining(counts []uint8) int {
	total := 0
	for _, c := range counts {
		total += int(c)
	}
	return total
}

// newEngine builds an independent macondo game plus move generator for one worker from the parsed position
func newEngine(pos *Position, lexicon, letterDist, strategy string, allowIncompleteBag bool, exchangeMin, maxDepth, oppCacheMB int) (*Engine, error) {
	cfg := config.DefaultConfig()
	rules, err := game.NewBasicGameRules(cfg, lexicon, board.CrosswordGameLayout, letterDist, game.CrossScoreAndSet, game.VarClassic)
	if err != nil {
		return nil, fmt.Errorf("creating game rules (is MACONDO_DATA_PATH / -data-path set, and is the %s lexicon installed?): %w", lexicon, err)
	}
	rules.SetExchangeLimit(exchangeMin)
	ld := rules.LetterDistribution()
	alph := ld.TileMapping()
	boardRows, err := boardRowsToMachineLetters(pos.BoardRows, alph)
	if err != nil {
		return nil, err
	}
	players := []*pb.PlayerInfo{{Nickname: "Player", RealName: "Player"}, {Nickname: "Opponent", RealName: "Opponent"}}
	racks := []string{pos.PlayerRack, pos.OpponentRack}
	scores := []int{pos.PlayerScore, pos.OpponentScore}
	g, err := game.NewFromSnapshot(rules, players, racks, scores, boardRows)
	if err != nil {
		return nil, fmt.Errorf("constructing game from position (the board+racks+bag use more of some tile than the %s distribution contains; -custom-letterdist=true avoids this by deriving counts from the position): %w", letterDist, err)
	}
	bagCounts, err := reconcileBag(g, pos, alph, allowIncompleteBag, len(ld.Distribution()))
	if err != nil {
		return nil, err
	}
	if pos.PlayerToMove {
		g.SetPlayerOnTurn(playerIdx)
	} else {
		g.SetPlayerOnTurn(opponentIdx)
	}
	g.SetPlaying(pb.PlayState_PLAYING)
	g.SetBackupMode(game.SimulationMode)
	g.SetStateStackLength(maxDepth + 4)
	g.SetMaxScorelessTurns(game.DefaultMaxScorelessTurns)
	g.RecalculateBoard()
	wg, err := kwg.GetKWG(cfg.WGLConfig(), lexicon, kwg.WithDistribution(letterDist))
	if err != nil {
		return nil, fmt.Errorf("loading %s KWG (expected under <data path>/lexica): %w", lexicon, err)
	}
	gen := movegen.NewGordonGenerator(wg, g.Board(), ld)
	gen.SetSortingParameter(movegen.SortByNone)
	smallMode := bagRemaining(bagCounts) == 0
	if smallMode {
		gen.SetPlayRecorder(movegen.AllPlaysSmallRecorder)
	} else {
		gen.SetPlayRecorder(movegen.AllPlaysRecorder)
	}
	gen.SetGenPass(false)
	gen.SetGame(g)
	singleByte := len(ld.Distribution()) <= 64
	var letterByte [64]byte
	if singleByte {
		for ml := 1; ml < len(ld.Distribution()); ml++ {
			ls := alph.Letter(tilemapping.MachineLetter(ml))
			if len(ls) != 1 {
				singleByte = false
				break
			}
			letterByte[ml] = ls[0]
		}
	}
	calcs, err := buildOpponentCalculators(strategy, lexicon, cfg)
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, rules: rules, g: g, gen: gen, alph: alph, ld: ld, bagMode: !smallMode, exchangeMin: exchangeMin, strategy: strategy, calcs: calcs, initialBagCounts: bagCounts, smallMode: smallMode, singleByte: singleByte, letterByte: letterByte}
	if smallMode {
		e.oppCache = newOppCache(oppCacheMB)
	}
	return e, nil
}

// buildOpponentCalculators maps an opponent strategy name to the macondo equity calculators that grade its moves
func buildOpponentCalculators(strategy, lexicon string, cfg *config.Config) ([]equity.EquityCalculator, error) {
	switch strategy {
	case "highscore":
		return nil, nil
	case "equity":
		c, err := equity.NewCombinedStaticCalculator(lexicon, cfg, "", "")
		if err != nil {
			return nil, fmt.Errorf("building macondo equity calculator (are the strategy data files installed under <data path>/strategy?): %w", err)
		}
		return []equity.EquityCalculator{c}, nil
	case "leave":
		c, err := equity.NewExhaustiveLeaveCalculator(lexicon, cfg, "")
		if err != nil {
			return nil, fmt.Errorf("building macondo leave calculator (are the strategy data files installed under <data path>/strategy?): %w", err)
		}
		return []equity.EquityCalculator{c}, nil
	case "endgame":
		lc, err := equity.NewExhaustiveLeaveCalculator(lexicon, cfg, "")
		if err != nil {
			return nil, fmt.Errorf("building macondo leave calculator (are the strategy data files installed under <data path>/strategy?): %w", err)
		}
		return []equity.EquityCalculator{lc, &equity.EndgameAdjustmentCalculator{}}, nil
	case "preendgame":
		lc, err := equity.NewExhaustiveLeaveCalculator(lexicon, cfg, "")
		if err != nil {
			return nil, fmt.Errorf("building macondo leave calculator (are the strategy data files installed under <data path>/strategy?): %w", err)
		}
		pc, err := equity.NewPreEndgameAdjustmentCalculator(cfg, lexicon, "")
		if err != nil {
			return nil, fmt.Errorf("building macondo pre-endgame calculator (are the strategy data files installed under <data path>/strategy?): %w", err)
		}
		return []equity.EquityCalculator{lc, pc}, nil
	default:
		return nil, fmt.Errorf("unknown -opponent-strategy %q (valid: %s)", strategy, strings.Join(opponentStrategies, "|"))
	}
}

// reconcileBag verifies the bag section against the tiles the distribution leaves over and returns the bag as counts
func reconcileBag(g *game.Game, pos *Position, alph *tilemapping.TileMapping, allowIncompleteBag bool, tableSize int) ([]uint8, error) {
	rem := g.Bag().TilesRemaining()
	counts := make([]uint8, tableSize)
	if pos.Bag == "" {
		if rem != 0 {
			if !allowIncompleteBag {
				leftovers := describeBagContents(g.Bag(), alph)
				return nil, fmt.Errorf("bag is not empty: board + racks leave %d tile(s) unaccounted for (%s); add a Bag section, fix the position, or pass -allow-incomplete-bag to force an empty bag", rem, leftovers)
			}
			drain := make([]tilemapping.MachineLetter, rem)
			if err := g.Bag().Draw(rem, drain); err != nil {
				return nil, fmt.Errorf("draining bag: %w", err)
			}
		}
		return counts, nil
	}
	for _, r := range pos.Bag {
		var ml tilemapping.MachineLetter
		if r == '?' {
			ml = 0
		} else {
			v, err := alph.Val(string(r))
			if err != nil {
				return nil, fmt.Errorf("bag letter %q not in alphabet: %w", r, err)
			}
			ml = v
		}
		if int(ml) >= tableSize {
			return nil, fmt.Errorf("bag letter %q outside distribution table", r)
		}
		counts[ml]++
	}
	if rem != bagRemaining(counts) {
		return nil, fmt.Errorf("bag mismatch: the Bag section lists %d tile(s) but the distribution leaves %d after the board and racks (%s); the Bag section must account for exactly the remaining tiles", bagRemaining(counts), rem, describeBagContents(g.Bag(), alph))
	}
	check := make([]int, tableSize)
	for _, ml := range g.Bag().Peek() {
		check[ml.Unblank()]++
	}
	for i := range counts {
		if int(counts[i]) != check[i] {
			return nil, fmt.Errorf("bag mismatch on tile index %d: the Bag section and the remaining distribution disagree", i)
		}
	}
	return counts, nil
}

// boardRowsToMachineLetters converts the text board rows into macondo machine letters
func boardRowsToMachineLetters(rows []string, alph *tilemapping.TileMapping) ([][]tilemapping.MachineLetter, error) {
	out := make([][]tilemapping.MachineLetter, len(rows))
	for i, row := range rows {
		mls := make([]tilemapping.MachineLetter, 0, boardDim)
		for _, r := range row {
			if r == '.' {
				mls = append(mls, 0)
				continue
			}
			ml, err := alph.Val(string(r))
			if err != nil {
				return nil, fmt.Errorf("board row %d: cannot map %q to a tile: %w", i+1, r, err)
			}
			mls = append(mls, ml)
		}
		out[i] = mls
	}
	return out, nil
}

// describeBagContents renders the current bag tiles as a sorted human readable string
func describeBagContents(bag *tilemapping.Bag, alph *tilemapping.TileMapping) string {
	tiles := bag.Peek()
	parts := make([]string, 0, len(tiles))
	for _, t := range tiles {
		parts = append(parts, t.UserVisible(alph, false))
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

// pbGameOver exposes the game over play state without spreading the protobuf import
func pbGameOver() pb.PlayState { return pb.PlayState_GAME_OVER }

// generatePlayerNode fills a level with every legal move for the player, copied into pooled storage and canonically sorted
func (e *Engine) generatePlayerNode(lvl *level) {
	onTurn := e.g.PlayerOnTurn()
	rack := e.g.RackFor(onTurn)
	if e.smallMode {
		e.generatePlayerSmall(lvl, rack)
		return
	}
	plays := e.gen.GenAll(rack, e.exchangeAllowed())
	n := 0
	for _, m := range plays {
		if a := m.Action(); a == move.MoveTypePlay || a == move.MoveTypeExchange {
			n++
		}
	}
	if n == 0 {
		e.fillForcedPass(lvl, rack)
		return
	}
	lvl.prepareRated(n)
	lvl.prepareMoves(n)
	i := 0
	for _, m := range plays {
		a := m.Action()
		if a != move.MoveTypePlay && a != move.MoveTypeExchange {
			continue
		}
		dst := &lvl.moves[i]
		dst.CopyFrom(m)
		e.rateInto(&lvl.rated[i], dst)
		i++
	}
	e.sortRated(lvl)
}

// generatePlayerSmall fills a player node from the compact recorder output without heap allocation
func (e *Engine) generatePlayerSmall(lvl *level, rack *tilemapping.Rack) {
	e.gen.GenAll(rack, false)
	sms := e.gen.SmallPlays()
	n := 0
	totTiles := 0
	for i := range sms {
		if sms[i].IsPass() {
			continue
		}
		n++
		totTiles += sms[i].PlayLength()
	}
	if n == 0 {
		e.fillForcedPass(lvl, rack)
		return
	}
	lvl.prepareRated(n)
	lvl.prepareMoves(n)
	lvl.prepareArenas(totTiles, n*7)
	tc, lc, j := 0, 0, 0
	for i := range sms {
		sm := &sms[i]
		if sm.IsPass() {
			continue
		}
		tiles := lvl.tileArena[tc : tc+sm.PlayLength()]
		leave := lvl.leaveArena[lc : lc+7]
		dst := &lvl.moves[j]
		used := e.decodeSmallPlay(sm, rack, dst, tiles, leave)
		tc += sm.PlayLength()
		lc += used
		row, col, vert := sm.CoordsAndVertical()
		lvl.rated[j] = Rated{M: dst, Score: sm.Score(), Row: row, Col: col, Vertical: vert}
		j++
	}
	e.sortRated(lvl)
}

// decodeSmallPlay reconstructs a full pooled move from the generator's compact encoding
func (e *Engine) decodeSmallPlay(sm *tinymove.SmallMove, rack *tilemapping.Rack, dst *move.Move, tiles, leave []tilemapping.MachineLetter) int {
	row, col, vert := sm.CoordsAndVertical()
	tm := uint64(sm.TinyMove())
	playLen := sm.PlayLength()
	b := e.g.Board()
	dr, dc := 0, 1
	if vert {
		dr, dc = 1, 0
	}
	var cnt [64]int
	for ml := 0; ml < len(rack.LetArr) && ml < 64; ml++ {
		cnt[ml] = int(rack.LetArr[ml])
	}
	blanks := (tm >> 12) & 0xFF
	bts := 20
	tidx := 0
	r, c := row, col
	for i := 0; i < playLen; i++ {
		if bl := b.GetLetter(r, c); bl != 0 {
			tiles[i] = 0
		} else {
			val := tilemapping.MachineLetter((tm >> bts) & 0x3F)
			if blanks&(1<<tidx) != 0 {
				tiles[i] = val.Blank()
				cnt[0]--
			} else {
				tiles[i] = val
				cnt[val]--
			}
			bts += 6
			tidx++
		}
		r += dr
		c += dc
	}
	li := 0
	for ml := 0; ml < 64; ml++ {
		for k := 0; k < cnt[ml]; k++ {
			leave[li] = tilemapping.MachineLetter(ml)
			li++
		}
	}
	dst.Set(tiles, leave[:li], sm.Score(), row, col, sm.TilesPlayed(), vert, move.MoveTypePlay, e.alph)
	return li
}

// sortRated orders a node's moves canonically using an index sort that avoids reflection and allocation
func (e *Engine) sortRated(lvl *level) {
	n := lvl.n
	if n < 2 {
		return
	}
	if cap(lvl.order) < n {
		lvl.order = make([]int32, n, n+n/2+64)
	} else {
		lvl.order = lvl.order[:n]
	}
	for i := range lvl.order {
		lvl.order[i] = int32(i)
	}
	rs := lvl.rated
	slices.SortFunc(lvl.order, func(a, b int32) int { return e.cmp(&rs[a], &rs[b]) })
	if cap(lvl.ratedAlt) < n {
		lvl.ratedAlt = make([]Rated, n, n+n/2+64)
	} else {
		lvl.ratedAlt = lvl.ratedAlt[:n]
	}
	for i, oi := range lvl.order {
		lvl.ratedAlt[i] = rs[oi]
	}
	lvl.rated, lvl.ratedAlt = lvl.ratedAlt, lvl.rated
}

// generateOpponentNode fills a level with the single opponent move selected by the configured strategy
func (e *Engine) generateOpponentNode(lvl *level) {
	onTurn := e.g.PlayerOnTurn()
	rack := e.g.RackFor(onTurn)
	if e.oppCache != nil && e.oppCache.lookup(e, rack, lvl) {
		return
	}
	if e.smallMode {
		e.generateOpponentSmall(lvl, rack, onTurn)
	} else {
		plays := e.gen.GenAll(rack, e.exchangeAllowed())
		pick := -1
		if e.strategy == "highscore" {
			pick = e.pickHighestScore(plays, rack)
		} else {
			pick = e.pickByEquity(plays, onTurn)
		}
		if pick < 0 {
			e.fillForcedPass(lvl, rack)
		} else {
			lvl.prepareRated(1)
			lvl.chosenMove.CopyFrom(plays[pick])
			e.rateInto(&lvl.rated[0], &lvl.chosenMove)
		}
	}
	lvl.chosen = 0
	if e.oppCache != nil {
		e.oppCache.store(lvl)
	}
}

// generateOpponentSmall selects the opponent's policy move from the compact recorder output
func (e *Engine) generateOpponentSmall(lvl *level, rack *tilemapping.Rack, mover int) {
	e.gen.GenAll(rack, false)
	sms := e.gen.SmallPlays()
	cands := 0
	only := -1
	for i := range sms {
		if !sms[i].IsPass() {
			cands++
			only = i
		}
	}
	if cands == 0 {
		e.fillForcedPass(lvl, rack)
		return
	}
	if cands == 1 {
		e.adoptSmall(lvl, rack, &sms[only])
		return
	}
	if e.strategy == "highscore" {
		e.pickSmallHighScore(lvl, rack, sms)
	} else {
		e.pickSmallEquity(lvl, rack, mover, sms)
	}
}

// adoptSmall decodes one chosen reply into the level's dedicated opponent storage
func (e *Engine) adoptSmall(lvl *level, rack *tilemapping.Rack, sm *tinymove.SmallMove) {
	lvl.prepareRated(1)
	e.decodeSmallPlay(sm, rack, &lvl.chosenMove, lvl.oppTiles[:sm.PlayLength()], lvl.oppLeave[:7])
	row, col, vert := sm.CoordsAndVertical()
	lvl.rated[0] = Rated{M: &lvl.chosenMove, Score: sm.Score(), Row: row, Col: col, Vertical: vert}
}

// pickSmallHighScore selects the highest scoring play, decoding only score tied candidates for the full tie break
func (e *Engine) pickSmallHighScore(lvl *level, rack *tilemapping.Rack, sms []tinymove.SmallMove) {
	best := -1
	ties := 0
	for i := range sms {
		if sms[i].IsPass() {
			continue
		}
		if best < 0 || sms[i].Score() > sms[best].Score() {
			best = i
			ties = 1
		} else if sms[i].Score() == sms[best].Score() {
			ties++
		}
	}
	if ties == 1 {
		e.adoptSmall(lvl, rack, &sms[best])
		return
	}
	target := sms[best].Score()
	n := 0
	tot := 0
	for i := range sms {
		if !sms[i].IsPass() && sms[i].Score() == target {
			n++
			tot += sms[i].PlayLength()
		}
	}
	lvl.prepareMoves(n)
	lvl.prepareArenas(tot, n*7)
	tc, lc, j := 0, 0, 0
	var bestR Rated
	first := true
	for i := range sms {
		sm := &sms[i]
		if sm.IsPass() || sm.Score() != target {
			continue
		}
		tiles := lvl.tileArena[tc : tc+sm.PlayLength()]
		leave := lvl.leaveArena[lc : lc+7]
		dst := &lvl.moves[j]
		used := e.decodeSmallPlay(sm, rack, dst, tiles, leave)
		tc += sm.PlayLength()
		lc += used
		row, col, vert := sm.CoordsAndVertical()
		cur := Rated{M: dst, Score: sm.Score(), Row: row, Col: col, Vertical: vert}
		if first || e.less(&cur, &bestR) {
			bestR = cur
			first = false
		}
		j++
	}
	lvl.prepareRated(1)
	lvl.rated[0] = bestR
}

// pickSmallEquity grades every candidate with the configured calculators using one reusable scratch move
func (e *Engine) pickSmallEquity(lvl *level, rack *tilemapping.Rack, mover int, sms []tinymove.SmallMove) {
	other := playerIdx
	if mover == playerIdx {
		other = opponentIdx
	}
	oppRack := e.g.RackFor(other)
	haveBest := false
	var bestEq float64
	var bestR Rated
	for i := range sms {
		sm := &sms[i]
		if sm.IsPass() {
			continue
		}
		e.decodeSmallPlay(sm, rack, &lvl.scratchMove, lvl.scratchTiles[:sm.PlayLength()], lvl.scratchLeave[:7])
		eq := 0.0
		for _, c := range e.calcs {
			eq += c.Equity(&lvl.scratchMove, e.g.Board(), e.g.Bag(), oppRack)
		}
		row, col, vert := sm.CoordsAndVertical()
		better := false
		if !haveBest || eq > bestEq {
			better = true
		} else if eq == bestEq {
			cur := Rated{M: &lvl.scratchMove, Score: sm.Score(), Row: row, Col: col, Vertical: vert}
			better = e.less(&cur, &bestR)
		}
		if better {
			ll := len(lvl.scratchMove.Leave())
			copy(lvl.oppTiles[:], lvl.scratchTiles[:sm.PlayLength()])
			copy(lvl.oppLeave[:], lvl.scratchLeave[:ll])
			lvl.chosenMove.Set(lvl.oppTiles[:sm.PlayLength()], lvl.oppLeave[:ll], sm.Score(), row, col, sm.TilesPlayed(), vert, move.MoveTypePlay, e.alph)
			bestR = Rated{M: &lvl.chosenMove, Score: sm.Score(), Row: row, Col: col, Vertical: vert}
			bestEq = eq
			haveBest = true
		}
	}
	lvl.prepareRated(1)
	lvl.rated[0] = bestR
}

// pickHighestScore selects the highest scoring tile play, falling back to a whole rack exchange only when no play exists
func (e *Engine) pickHighestScore(plays []*move.Move, rack *tilemapping.Rack) int {
	bestPlay := -1
	fullExchange := -1
	scratch := Rated{}
	best := Rated{}
	for idx, m := range plays {
		switch m.Action() {
		case move.MoveTypePlay:
			e.rateInto(&scratch, m)
			if bestPlay < 0 || e.less(&scratch, &best) {
				bestPlay = idx
				best = scratch
			}
		case move.MoveTypeExchange:
			if m.TilesPlayed() == int(rack.NumTiles()) {
				fullExchange = idx
			}
		}
	}
	if bestPlay >= 0 {
		return bestPlay
	}
	return fullExchange
}

// pickByEquity selects the candidate move macondo's calculators grade highest, plays and exchanges alike
func (e *Engine) pickByEquity(plays []*move.Move, mover int) int {
	other := playerIdx
	if mover == playerIdx {
		other = opponentIdx
	}
	oppRack := e.g.RackFor(other)
	only := -1
	count := 0
	for idx, m := range plays {
		if a := m.Action(); a == move.MoveTypePlay || a == move.MoveTypeExchange {
			only = idx
			count++
		}
	}
	if count == 1 {
		return only
	}
	pick := -1
	var bestEq float64
	scratch := Rated{}
	best := Rated{}
	for idx, m := range plays {
		if a := m.Action(); a != move.MoveTypePlay && a != move.MoveTypeExchange {
			continue
		}
		eq := 0.0
		for _, c := range e.calcs {
			eq += c.Equity(m, e.g.Board(), e.g.Bag(), oppRack)
		}
		e.rateInto(&scratch, m)
		if pick < 0 || eq > bestEq || (eq == bestEq && e.less(&scratch, &best)) {
			pick = idx
			bestEq = eq
			best = scratch
		}
	}
	return pick
}

// fillForcedPass sets a level to contain the single legal forced pass move
func (e *Engine) fillForcedPass(lvl *level, rack *tilemapping.Rack) {
	lvl.prepareRated(1)
	pm := move.NewPassMove(rack.TilesOn(), e.alph)
	lvl.rated[0] = Rated{M: pm, IsPass: true, Row: -1, Col: -1, desc: "PASS +0", descOK: true, wordOK: true, keyOK: true}
}

// rateInto initializes the comparator annotations for one generated move
func (e *Engine) rateInto(r *Rated, m *move.Move) {
	if m.Action() == move.MoveTypeExchange {
		*r = Rated{M: m, IsExchange: true, Row: -1, Col: -1, wordOK: true}
		return
	}
	row, col, vert := m.CoordsAndVertical()
	*r = Rated{M: m, Score: m.Score(), Row: row, Col: col, Vertical: vert}
}

// exchangeAllowed reports whether exchanges are legal in the current bag state
func (e *Engine) exchangeAllowed() bool {
	return e.bagMode && e.g.Bag().TilesRemaining() >= e.exchangeMin
}

// setRackWithDraw returns a side's rack to the bag and sets it to the move leave plus a specific drawn tile set
func (e *Engine) setRackWithDraw(who int, leave tilemapping.MachineWord, draw []tilemapping.MachineLetter) error {
	rw := make(tilemapping.MachineWord, 0, len(leave)+len(draw))
	rw = append(rw, leave...)
	rw = append(rw, draw...)
	rack := tilemapping.RackFromString(rw.UserVisible(e.alph), e.alph)
	e.g.ThrowRacksInFor(who)
	if err := e.g.SetRackForOnly(who, rack); err != nil {
		return fmt.Errorf("applying drawn tiles: %w", err)
	}
	return nil
}

// drawAnnotation renders the tiles drawn on a branch for move history lines
func (e *Engine) drawAnnotation(draw []tilemapping.MachineLetter) string {
	if len(draw) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(" (drew ")
	for _, ml := range draw {
		sb.WriteString(ml.UserVisible(e.alph, false))
	}
	sb.WriteString(")")
	return sb.String()
}

// drawCount returns how many tiles a move draws from a bag with the given tiles remaining
func drawCount(rm *Rated, remaining int) int {
	if rm.IsPass {
		return 0
	}
	k := rm.M.TilesPlayed()
	if k > remaining {
		k = remaining
	}
	return k
}

// returnedTiles lists the tiles a move puts back into the bag
func returnedTiles(rm *Rated) []tilemapping.MachineLetter {
	if !rm.IsExchange {
		return nil
	}
	return rm.M.Tiles()
}

// less is the single deterministic comparator that orders player branches and breaks opponent policy ties
func (e *Engine) less(a, b *Rated) bool {
	return e.cmp(a, b) < 0
}

// cmp is the canonical comparator returning a negative value when a orders before b
func (e *Engine) cmp(a, b *Rated) int {
	if a.Score != b.Score {
		if a.Score > b.Score {
			return -1
		}
		return 1
	}
	if a.IsExchange != b.IsExchange {
		if !a.IsExchange {
			return -1
		}
		return 1
	}
	if c := e.cmpWord(a, b); c != 0 {
		return c
	}
	if a.Row != b.Row {
		if a.Row < b.Row {
			return -1
		}
		return 1
	}
	if a.Col != b.Col {
		if a.Col < b.Col {
			return -1
		}
		return 1
	}
	if a.Vertical != b.Vertical {
		if !a.Vertical {
			return -1
		}
		return 1
	}
	return strings.Compare(e.key(a), e.key(b))
}

// cmpWord compares the formed word tie break without allocating when the alphabet permits
func (e *Engine) cmpWord(a, b *Rated) int {
	if e.singleByte {
		return bytes.Compare(e.wordBytes(a, e.wordA[:0]), e.wordBytes(b, e.wordB[:0]))
	}
	return strings.Compare(e.word(a), e.word(b))
}

// wordBytes writes the tie break word into buf, mirroring the string path byte for byte
func (e *Engine) wordBytes(r *Rated, buf []byte) []byte {
	if r.IsExchange || r.IsPass {
		return buf
	}
	w := e.lineWordBytes(r.Row, r.Col, r.Vertical, r.M.Tiles(), buf)
	if len(w) <= 1 {
		var keep [1]byte
		kn := copy(keep[:], w)
		cw := e.lineWordBytes(r.Row, r.Col, !r.Vertical, r.M.Tiles()[:1], buf)
		if len(cw) > kn {
			return cw
		}
		return append(buf[:0], keep[:kn]...)
	}
	return w
}

// lineWordBytes walks a board line composing the formed word into buf using the single byte letter table
func (e *Engine) lineWordBytes(row, col int, vertical bool, tiles tilemapping.MachineWord, buf []byte) []byte {
	b := e.g.Board()
	dim := b.Dim()
	dr, dc := 0, 1
	if vertical {
		dr, dc = 1, 0
	}
	out := buf[:0]
	back := 0
	pr, pc := row-dr, col-dc
	for pr >= 0 && pc >= 0 && b.GetLetter(pr, pc) != 0 {
		pr -= dr
		pc -= dc
		back++
	}
	pr, pc = pr+dr, pc+dc
	for i := 0; i < back; i++ {
		out = append(out, e.letterByte[b.GetLetter(pr, pc).Unblank()])
		pr += dr
		pc += dc
	}
	r, c := row, col
	for i := 0; i < len(tiles) && r < dim && c < dim; i++ {
		ml := tiles[i]
		if ml == 0 {
			ml = b.GetLetter(r, c)
		}
		out = append(out, e.letterByte[ml.Unblank()])
		r += dr
		c += dc
	}
	for r < dim && c < dim && b.GetLetter(r, c) != 0 {
		out = append(out, e.letterByte[b.GetLetter(r, c).Unblank()])
		r += dr
		c += dc
	}
	return out
}

// word lazily computes and memoizes the alphabetical tie break word for a move
func (e *Engine) word(r *Rated) string {
	if !r.wordOK {
		r.word = e.tiebreakWord(r.M)
		r.wordOK = true
	}
	return r.word
}

// key lazily computes and memoizes the final deterministic tie break key for a move
func (e *Engine) key(r *Rated) string {
	if !r.keyOK {
		r.key = r.M.TilesString() + "/" + r.M.LeaveString()
		r.keyOK = true
	}
	return r.key
}

// desc lazily computes and memoizes the human readable description of a move
func (e *Engine) desc(r *Rated) string {
	if !r.descOK {
		if r.IsExchange {
			r.desc = fmt.Sprintf("EXCH %s +0", r.M.TilesString())
		} else {
			r.desc = fmt.Sprintf("%s %s +%d", r.M.BoardCoords(), r.M.TilesString(), r.Score)
		}
		r.descOK = true
	}
	return r.desc
}

// tiebreakWord computes the formed word used for alphabetical comparison of equal scoring moves
func (e *Engine) tiebreakWord(m *move.Move) string {
	row, col, vert := m.CoordsAndVertical()
	w := e.lineWord(row, col, vert, m.Tiles())
	if len(w) <= 1 {
		if cw := e.lineWord(row, col, !vert, m.Tiles()[:1]); len(cw) > len(w) {
			return cw
		}
	}
	return w
}

// lineWord walks a board line through the move span composing the full word including played through tiles
func (e *Engine) lineWord(row, col int, vertical bool, tiles tilemapping.MachineWord) string {
	b := e.g.Board()
	dim := b.Dim()
	dr, dc := 0, 1
	if vertical {
		dr, dc = 1, 0
	}
	var sb strings.Builder
	pr, pc := row-dr, col-dc
	var back []tilemapping.MachineLetter
	for pr >= 0 && pc >= 0 && b.GetLetter(pr, pc) != 0 {
		back = append(back, b.GetLetter(pr, pc))
		pr -= dr
		pc -= dc
	}
	for i := len(back) - 1; i >= 0; i-- {
		sb.WriteString(e.alph.Letter(back[i].Unblank()))
	}
	r, c := row, col
	for i := 0; i < len(tiles) && r < dim && c < dim; i++ {
		ml := tiles[i]
		if ml == 0 {
			ml = b.GetLetter(r, c)
		}
		sb.WriteString(e.alph.Letter(ml.Unblank()))
		r += dr
		c += dc
	}
	for r < dim && c < dim && b.GetLetter(r, c) != 0 {
		sb.WriteString(e.alph.Letter(b.GetLetter(r, c).Unblank()))
		r += dr
		c += dc
	}
	return sb.String()
}