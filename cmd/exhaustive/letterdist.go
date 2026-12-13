package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// tallyPositionTiles counts every tile in the position by its distribution letter, with blanks tallied under the ? row
func tallyPositionTiles(pos *Position) map[string]int {
	counts := map[string]int{}
	for _, row := range pos.BoardRows {
		for _, r := range row {
			if r == '.' {
				continue
			}
			if r >= 'a' && r <= 'z' {
				counts["?"]++
				continue
			}
			counts[string(r)]++
		}
	}
	for _, s := range []string{pos.PlayerRack, pos.OpponentRack, pos.Bag} {
		for _, r := range s {
			counts[strings.ToUpper(string(r))]++
		}
	}
	return counts
}

// buildCustomDistributionCSV rewrites the base distribution's count column so tile counts exactly match the position
func buildCustomDistributionCSV(basePath string, counts map[string]int) (string, error) {
	data, err := os.ReadFile(basePath)
	if err != nil {
		return "", fmt.Errorf("reading base letter distribution %s: %w", basePath, err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\r\n"), "\n")
	seen := map[string]bool{}
	var out strings.Builder
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		fields := strings.Split(trimmed, ",")
		if len(fields) < 4 {
			return "", fmt.Errorf("unexpected letter distribution row %q in %s", trimmed, basePath)
		}
		letter := fields[0]
		fields[1] = fmt.Sprintf("%d", counts[letter])
		seen[letter] = true
		out.WriteString(strings.Join(fields, ","))
		out.WriteByte('\n')
	}
	for letter, c := range counts {
		if c > 0 && !seen[letter] {
			return "", fmt.Errorf("position uses tile %q which does not exist in the base letter distribution", letter)
		}
	}
	return out.String(), nil
}

// prepareCustomDistribution installs a position-derived letter distribution into the data directory and returns its name
func prepareCustomDistribution(pos *Position, baseDist string) (string, func(), error) {
	dataPath := os.Getenv("MACONDO_DATA_PATH")
	basePath := filepath.Join(dataPath, "letterdistributions", baseDist)
	counts := tallyPositionTiles(pos)
	csv, err := buildCustomDistributionCSV(basePath, counts)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256([]byte(csv))
	name := "exhaustive-" + hex.EncodeToString(sum[:])[:12]
	path := filepath.Join(dataPath, "letterdistributions", name)
	tmp := path + ".partial"
	if err := os.WriteFile(tmp, []byte(csv), 0o644); err != nil {
		return "", nil, fmt.Errorf("writing custom letter distribution: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", nil, fmt.Errorf("installing custom letter distribution: %w", err)
	}
	total := 0
	for _, c := range counts {
		total += c
	}
	fmt.Fprintf(os.Stderr, "%s generated custom letter distribution %s from the position (%d tiles)\n", logPrefix(codeYellow), name, total)
	return name, func() { os.Remove(path) }, nil
}