package main

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

//go:embed explorer.html
var explorerPage string

const explorerChunkChars = 32_000_000

var explorerMoveLine = regexp.MustCompile(`^([PO]): (?:(PASS) \+0|EXCH (\S+) \+0|(\S+) (\S+) \+(\d+))(?: \(drew (\S+)\))?$`)

type explorerMove struct {
	player byte
	kind   int
	coords string
	tiles  string
	score  int
	drew   string
}

type explorerPath struct {
	moves []explorerMove
	ps    int
	os    int
}

type explorerNode struct {
	parent int32
	pm     int32
	om     int32
	kids   []int32
	kidMap map[[2]int32]int32
	paths  int32
	finals [][3]int32
}

type explorerTree struct {
	moves   []explorerMove
	moveIdx map[explorerMove]int32
	nodes   []explorerNode
}

// parseWinningPaths reads every complete winning path from an exhaustive listing
func parseWinningPaths(r io.Reader, each func(explorerPath)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var cur *explorerPath
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		switch {
		case strings.HasPrefix(line, "Winning Path #"):
			cur = &explorerPath{}
		case cur == nil:
		case strings.HasPrefix(line, "Player: "):
			cur.ps, _ = strconv.Atoi(strings.TrimSpace(line[8:]))
		case strings.HasPrefix(line, "Opponent: "):
			cur.os, _ = strconv.Atoi(strings.TrimSpace(line[10:]))
			each(*cur)
			cur = nil
		default:
			m := explorerMoveLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			mv := explorerMove{player: m[1][0], drew: m[7]}
			switch {
			case m[2] != "":
				mv.kind = 2
			case m[3] != "":
				mv.kind, mv.tiles = 1, m[3]
			default:
				mv.coords, mv.tiles = m[4], m[5]
				mv.score, _ = strconv.Atoi(m[6])
			}
			cur.moves = append(cur.moves, mv)
		}
	}
	return sc.Err()
}

// newExplorerTree starts an empty tree holding only the starting position
func newExplorerTree() *explorerTree {
	return &explorerTree{moveIdx: map[explorerMove]int32{}, nodes: []explorerNode{{parent: -1, pm: -1, om: -1}}}
}

// moveID interns a move, numbering distinct moves in the order they first appear
func (t *explorerTree) moveID(mv *explorerMove) int32 {
	if mv == nil {
		return -1
	}
	if id, ok := t.moveIdx[*mv]; ok {
		return id
	}
	id := int32(len(t.moves))
	t.moves = append(t.moves, *mv)
	t.moveIdx[*mv] = id
	return id
}

// add threads one winning path into the tree as player move and reply pairs
func (t *explorerTree) add(p explorerPath, playerFirst bool) {
	cur := int32(0)
	t.nodes[0].paths++
	i := 0
	if !playerFirst && len(p.moves) > 0 && p.moves[0].player == 'O' {
		cur = t.step(cur, nil, &p.moves[0])
		i = 1
	}
	for i < len(p.moves) {
		pm := &p.moves[i]
		var om *explorerMove
		if i+1 < len(p.moves) && p.moves[i+1].player == 'O' {
			om = &p.moves[i+1]
			i += 2
		} else {
			i++
		}
		cur = t.step(cur, pm, om)
	}
	fin := &t.nodes[cur].finals
	for j := range *fin {
		if (*fin)[j][0] == int32(p.ps) && (*fin)[j][1] == int32(p.os) {
			(*fin)[j][2]++
			return
		}
	}
	*fin = append(*fin, [3]int32{int32(p.ps), int32(p.os), 1})
}

// step follows or creates the child of a node reached by one move pair
func (t *explorerTree) step(cur int32, pm, om *explorerMove) int32 {
	key := [2]int32{t.moveID(pm), t.moveID(om)}
	n := &t.nodes[cur]
	if n.kidMap == nil {
		n.kidMap = map[[2]int32]int32{}
	}
	nxt, ok := n.kidMap[key]
	if !ok {
		nxt = int32(len(t.nodes))
		n.kidMap[key] = nxt
		n.kids = append(n.kids, nxt)
		t.nodes = append(t.nodes, explorerNode{parent: cur, pm: key[0], om: key[1]})
	}
	t.nodes[nxt].paths++
	return nxt
}

type explorerWriter struct {
	w       *bufio.Writer
	name    string
	chars   int
	started bool
	err     error
}

// put writes raw page text, remembering the first error
func (ew *explorerWriter) put(s string) {
	if ew.err == nil {
		_, ew.err = ew.w.WriteString(s)
	}
}

// item appends one encoded array element, splitting into a new script block before a block grows too large for a browser to parse
func (ew *explorerWriter) item(s string) {
	if ew.started && ew.chars+len(s)+1 > explorerChunkChars {
		ew.put("]</script>\n")
		ew.started = false
	}
	if !ew.started {
		ew.put(`<script type="application/json" data-a="` + ew.name + `">[`)
		ew.started, ew.chars = true, 0
	} else {
		ew.put(",")
		ew.chars++
	}
	ew.put(s)
	ew.chars += len(s)
}

// array writes one named column as one or more script blocks
func (ew *explorerWriter) array(name string, n int, at func(int) string) {
	ew.name, ew.started = name, false
	for i := 0; i < n; i++ {
		ew.item(at(i))
	}
	if !ew.started {
		ew.put(`<script type="application/json" data-a="` + name + `">[`)
	}
	ew.put("]</script>\n")
	ew.started = false
}

// jsonString encodes a string for safe embedding inside an html script block
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// writeExplorer builds the interactive winning-line explorer page from a winning path listing
func writeExplorer(listing string, pos *Position, name, out string) (int, error) {
	f, err := os.Open(listing)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	t := newExplorerTree()
	paths := 0
	if err := parseWinningPaths(bufio.NewReaderSize(f, 1<<20), func(p explorerPath) {
		t.add(p, pos.PlayerToMove)
		paths++
	}); err != nil {
		return 0, fmt.Errorf("reading %s: %w", listing, err)
	}
	if paths == 0 {
		return 0, fmt.Errorf("%s holds no complete winning path", listing)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return 0, err
	}
	tmp := out + ".tmp"
	of, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	ew := &explorerWriter{w: bufio.NewWriterSize(of, 1<<20)}
	head, tail, ok := strings.Cut(explorerPage, "__DATA__")
	if !ok {
		of.Close()
		os.Remove(tmp)
		return 0, fmt.Errorf("explorer page template is missing its data marker")
	}
	meta, _ := json.Marshal(map[string]any{
		"name": name,
		"position": map[string]any{
			"board": pos.BoardRows, "prack": pos.PlayerRack, "orack": pos.OpponentRack, "bag": pos.Bag,
			"pscore": pos.PlayerScore, "oscore": pos.OpponentScore, "playerFirst": pos.PlayerToMove,
		},
	})
	ew.put(head)
	ew.put(`<script type="application/json" id="meta">` + string(meta) + "</script>\n")
	strs, strIdx := []string{""}, map[string]int{"": 0}
	sid := func(s string) int {
		if i, ok := strIdx[s]; ok {
			return i
		}
		strIdx[s] = len(strs)
		strs = append(strs, s)
		return len(strs) - 1
	}
	mc, mt, md := make([]int, len(t.moves)), make([]int, len(t.moves)), make([]int, len(t.moves))
	for i, mv := range t.moves {
		mc[i], mt[i], md[i] = sid(mv.coords), sid(mv.tiles), sid(mv.drew)
	}
	num := func(v int) string { return strconv.Itoa(v) }
	ew.array("s", len(strs), func(i int) string { return jsonString(strs[i]) })
	ew.array("mp", len(t.moves), func(i int) string { return num(int(t.moves[i].player - 'O')) })
	ew.array("mk", len(t.moves), func(i int) string { return num(t.moves[i].kind) })
	ew.array("mc", len(t.moves), func(i int) string { return num(mc[i]) })
	ew.array("mt", len(t.moves), func(i int) string { return num(mt[i]) })
	ew.array("ms", len(t.moves), func(i int) string { return num(t.moves[i].score) })
	ew.array("md", len(t.moves), func(i int) string { return num(md[i]) })
	nn := len(t.nodes)
	ew.array("np", nn, func(i int) string { return num(int(t.nodes[i].parent)) })
	ew.array("na", nn, func(i int) string { return num(int(t.nodes[i].pm)) })
	ew.array("nb", nn, func(i int) string { return num(int(t.nodes[i].om)) })
	ew.array("nn", nn, func(i int) string { return num(int(t.nodes[i].paths)) })
	kidOff, finOff := make([]int, nn+1), make([]int, nn+1)
	for i := range t.nodes {
		kidOff[i+1] = kidOff[i] + len(t.nodes[i].kids)
		finOff[i+1] = finOff[i] + len(t.nodes[i].finals)
	}
	ew.array("nk", nn+1, func(i int) string { return num(kidOff[i]) })
	kids, fins := make([]int32, 0, kidOff[nn]), make([][3]int32, 0, finOff[nn])
	for i := range t.nodes {
		kids = append(kids, t.nodes[i].kids...)
		fins = append(fins, t.nodes[i].finals...)
	}
	ew.array("kd", len(kids), func(i int) string { return num(int(kids[i])) })
	ew.array("fo", nn+1, func(i int) string { return num(finOff[i]) })
	ew.array("fa", len(fins), func(i int) string { return num(int(fins[i][0])) })
	ew.array("fb", len(fins), func(i int) string { return num(int(fins[i][1])) })
	ew.array("fc", len(fins), func(i int) string { return num(int(fins[i][2])) })
	ew.put(tail)
	if ew.err == nil {
		ew.err = ew.w.Flush()
	}
	if cerr := of.Close(); ew.err == nil {
		ew.err = cerr
	}
	if ew.err != nil {
		os.Remove(tmp)
		return 0, ew.err
	}
	if err := os.Rename(tmp, out); err != nil {
		os.Remove(tmp)
		return 0, err
	}
	return paths, nil
}
