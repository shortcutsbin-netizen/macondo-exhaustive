package main

import (
	"unsafe"

	"github.com/domino14/macondo/move"
	"github.com/domino14/word-golib/tilemapping"
)

const oppKeyBytes = boardDim*boardDim + 8

type oppEntry struct {
	hash        uint64
	score       int16
	used        bool
	isPass      bool
	vert        bool
	row, col    int8
	tilesLen    uint8
	leaveLen    uint8
	tilesPlayed uint8
	key         [oppKeyBytes]byte
	tiles       [boardDim]tilemapping.MachineLetter
	leave       [7]tilemapping.MachineLetter
}

type oppCache struct {
	entries       []oppEntry
	lookups, hits int64
	key           [oppKeyBytes]byte
	hash          uint64
}

// newOppCache sizes a direct mapped opponent reply cache to roughly the requested megabytes
func newOppCache(mb int) *oppCache {
	if mb <= 0 {
		return nil
	}
	per := int(unsafe.Sizeof(oppEntry{}))
	n := (mb << 20) / per
	if n < 1024 {
		n = 1024
	}
	return &oppCache{entries: make([]oppEntry, n)}
}

// buildKey snapshots the exact board and rack into the probe key and computes its hash
func (oc *oppCache) buildKey(e *Engine, rack *tilemapping.Rack) {
	b := e.g.Board()
	i := 0
	for r := 0; r < boardDim; r++ {
		for c := 0; c < boardDim; c++ {
			oc.key[i] = byte(b.GetLetter(r, c))
			i++
		}
	}
	total := 0
	for ml := 0; ml < len(rack.LetArr) && total < 7; ml++ {
		for k := 0; k < int(rack.LetArr[ml]); k++ {
			oc.key[i+1+total] = byte(ml)
			total++
		}
	}
	oc.key[i] = byte(total)
	for j := i + 1 + total; j < len(oc.key); j++ {
		oc.key[j] = 0
	}
	h := uint64(14695981039346656037)
	for _, kb := range oc.key {
		h ^= uint64(kb)
		h *= 1099511628211
	}
	oc.hash = h
}

// lookup restores the reply previously chosen for the exact current position, reporting whether it hit
func (oc *oppCache) lookup(e *Engine, rack *tilemapping.Rack, lvl *level) bool {
	oc.lookups++
	oc.buildKey(e, rack)
	ent := &oc.entries[oc.hash%uint64(len(oc.entries))]
	if !ent.used || ent.hash != oc.hash || ent.key != oc.key {
		return false
	}
	oc.hits++
	if ent.isPass {
		e.fillForcedPass(lvl, rack)
		lvl.chosen = 0
		return true
	}
	lvl.prepareRated(1)
	copy(lvl.oppTiles[:], ent.tiles[:ent.tilesLen])
	copy(lvl.oppLeave[:], ent.leave[:ent.leaveLen])
	lvl.chosenMove.Set(lvl.oppTiles[:ent.tilesLen], lvl.oppLeave[:ent.leaveLen], int(ent.score), int(ent.row), int(ent.col), int(ent.tilesPlayed), ent.vert, move.MoveTypePlay, e.alph)
	lvl.rated[0] = Rated{M: &lvl.chosenMove, Score: int(ent.score), Row: int(ent.row), Col: int(ent.col), Vertical: ent.vert}
	lvl.chosen = 0
	return true
}

// store records the reply chosen for the position captured by the last lookup miss
func (oc *oppCache) store(lvl *level) {
	rm := &lvl.rated[0]
	if rm.IsExchange {
		return
	}
	ent := &oc.entries[oc.hash%uint64(len(oc.entries))]
	ent.used = true
	ent.hash = oc.hash
	ent.key = oc.key
	ent.isPass = rm.IsPass
	if rm.IsPass {
		return
	}
	t := rm.M.Tiles()
	lv := rm.M.Leave()
	ent.tilesLen = uint8(len(t))
	ent.leaveLen = uint8(len(lv))
	copy(ent.tiles[:], t)
	copy(ent.leave[:], lv)
	ent.score = int16(rm.Score)
	ent.row = int8(rm.Row)
	ent.col = int8(rm.Col)
	ent.vert = rm.Vertical
	ent.tilesPlayed = uint8(rm.M.TilesPlayed())
}