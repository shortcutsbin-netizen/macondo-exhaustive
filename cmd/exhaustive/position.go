package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

const boardDim = 15

type Position struct {
	BoardRows     []string
	PlayerRack    string
	OpponentRack  string
	Bag           string
	PlayerScore   int
	OpponentScore int
	PlayerToMove  bool
	sourceText    string
}

// decodePositionText turns a position file's bytes into text, accepting the byte order marks Windows editors and shells add
func decodePositionText(data []byte) (string, error) {
	switch {
	case len(data) >= 3 && data[0] == 0xef && data[1] == 0xbb && data[2] == 0xbf:
		return string(data[3:]), nil
	case len(data) >= 2 && ((data[0] == 0xff && data[1] == 0xfe) || (data[0] == 0xfe && data[1] == 0xff)):
		if len(data)%2 != 0 {
			return "", fmt.Errorf("the file looks like UTF-16 but has an odd number of bytes; save it as UTF-8 or plain text")
		}
		units := make([]uint16, 0, len(data)/2-1)
		for i := 2; i < len(data); i += 2 {
			if data[0] == 0xff {
				units = append(units, uint16(data[i])|uint16(data[i+1])<<8)
			} else {
				units = append(units, uint16(data[i])<<8|uint16(data[i+1]))
			}
		}
		return string(utf16.Decode(units)), nil
	}
	return string(data), nil
}

// parsePositionFile reads a position from the section based text format described in the readme
func parsePositionFile(path string) (*Position, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("opening position file: %w", err)
	}
	text, err := decodePositionText(data)
	if err != nil {
		return nil, fmt.Errorf("reading position file: %w", err)
	}
	pos := &Position{}
	var section string
	var boardRows []string
	seen := map[string]bool{}
	haveTurn := false
	sc := bufio.NewScanner(strings.NewReader(text))
	lineNo := 0
	for sc.Scan() {
		lineNo++
		raw := strings.TrimRight(sc.Text(), " \t\r")
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasSuffix(lower, ":") {
			hdr := strings.TrimSpace(strings.TrimSuffix(lower, ":"))
			switch hdr {
			case "board", "player rack", "opponent rack", "bag", "player score", "opponent score", "turn":
				if seen[hdr] {
					return nil, fmt.Errorf("line %d: duplicate section %q", lineNo, hdr)
				}
				seen[hdr] = true
				section = hdr
				continue
			default:
				return nil, fmt.Errorf("line %d: unknown section header %q", lineNo, line)
			}
		}
		switch section {
		case "board":
			row := strings.ReplaceAll(line, " ", "")
			if len(boardRows) >= boardDim {
				return nil, fmt.Errorf("line %d: more than %d board rows", lineNo, boardDim)
			}
			if len(row) != boardDim {
				return nil, fmt.Errorf("line %d: board row %d has %d squares, want %d", lineNo, len(boardRows)+1, len(row), boardDim)
			}
			for _, r := range row {
				if r == '.' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
					continue
				}
				return nil, fmt.Errorf("line %d: invalid board character %q (use '.', 'A'-'Z', or 'a'-'z' for blanks)", lineNo, r)
			}
			boardRows = append(boardRows, row)
		case "player rack", "opponent rack":
			rack := strings.ToUpper(strings.ReplaceAll(line, " ", ""))
			if len(rack) < 1 || len(rack) > 7 {
				return nil, fmt.Errorf("line %d: rack %q must have 1-7 tiles", lineNo, rack)
			}
			for _, r := range rack {
				if r == '?' || (r >= 'A' && r <= 'Z') {
					continue
				}
				return nil, fmt.Errorf("line %d: invalid rack character %q (use 'A'-'Z' or '?')", lineNo, r)
			}
			if section == "player rack" {
				if pos.PlayerRack != "" {
					return nil, fmt.Errorf("line %d: multiple player rack lines", lineNo)
				}
				pos.PlayerRack = rack
			} else {
				if pos.OpponentRack != "" {
					return nil, fmt.Errorf("line %d: multiple opponent rack lines", lineNo)
				}
				pos.OpponentRack = rack
			}
		case "bag":
			tiles := strings.ToUpper(strings.ReplaceAll(line, " ", ""))
			for _, r := range tiles {
				if r == '?' || (r >= 'A' && r <= 'Z') {
					continue
				}
				return nil, fmt.Errorf("line %d: invalid bag character %q (use 'A'-'Z' or '?')", lineNo, r)
			}
			pos.Bag += tiles
		case "player score", "opponent score":
			n, err := strconv.Atoi(line)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("line %d: invalid score %q", lineNo, line)
			}
			if section == "player score" {
				pos.PlayerScore = n
			} else {
				pos.OpponentScore = n
			}
		case "turn":
			switch strings.ToUpper(line) {
			case "PLAYER":
				pos.PlayerToMove = true
			case "OPPONENT":
				pos.PlayerToMove = false
			default:
				return nil, fmt.Errorf("line %d: Turn must be PLAYER or OPPONENT, got %q", lineNo, line)
			}
			haveTurn = true
		default:
			return nil, fmt.Errorf("line %d: content %q before any section header", lineNo, line)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading position file: %w", err)
	}
	if len(boardRows) != boardDim {
		return nil, fmt.Errorf("board has %d rows, want %d", len(boardRows), boardDim)
	}
	if pos.PlayerRack == "" {
		return nil, fmt.Errorf("missing Player Rack section")
	}
	if pos.OpponentRack == "" {
		return nil, fmt.Errorf("missing Opponent Rack section")
	}
	if !seen["player score"] || !seen["opponent score"] {
		return nil, fmt.Errorf("missing Player Score and/or Opponent Score section")
	}
	if !haveTurn {
		return nil, fmt.Errorf("missing Turn section")
	}
	pos.BoardRows = boardRows
	var sb strings.Builder
	for _, r := range boardRows {
		sb.WriteString(r)
		sb.WriteByte('\n')
	}
	fmt.Fprintf(&sb, "P:%s O:%s B:%s PS:%d OS:%d T:%v\n", sortedTiles(pos.PlayerRack), sortedTiles(pos.OpponentRack), sortedTiles(pos.Bag), pos.PlayerScore, pos.OpponentScore, pos.PlayerToMove)
	pos.sourceText = sb.String()
	return pos, nil
}

// sortedTiles returns a tile string with its characters sorted so tile order never affects identity
func sortedTiles(s string) string {
	b := []byte(s)
	sort.Slice(b, func(i, j int) bool { return b[i] < b[j] })
	return string(b)
}

// hash returns a stable digest of the position and search settings used to guard checkpoint resumption
func (p *Position) hash(lexicon, letterDist, strategy string, customDist bool) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|custom=%v", p.sourceText, lexicon, letterDist, strategy, customDist)))
	return hex.EncodeToString(h[:])
}