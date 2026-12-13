package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const blockSentinel = "@@BLOCK@@"

type blockWriter struct {
	f *os.File
	w *bufio.Writer
}

// newBlockWriter opens a buffered block stream, truncating or appending as requested
func newBlockWriter(path string, appendMode bool) (*blockWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	flags := os.O_CREATE | os.O_WRONLY
	if appendMode {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return nil, err
	}
	return &blockWriter{f: f, w: bufio.NewWriterSize(f, 1<<16)}, nil
}

// newDiscardWriter returns a block writer that accepts and drops every block, used when an output file is disabled
func newDiscardWriter() *blockWriter {
	return &blockWriter{w: bufio.NewWriter(io.Discard)}
}

// tempWinningPath writes one sentinel prefixed winning path block body to a task temp file
func (bw *blockWriter) tempWinningPath(history []string, playerScore, oppScore int) error {
	fmt.Fprintln(bw.w, blockSentinel)
	for _, h := range history {
		fmt.Fprintln(bw.w, h)
	}
	_, err := fmt.Fprintf(bw.w, "\nFinal Score\n\nPlayer: %d\nOpponent: %d\n\n----------------\n\n", playerScore, oppScore)
	return err
}

// tempDecisionStats writes one sentinel prefixed decision stats block body to a task temp file
func (bw *blockWriter) tempDecisionStats(history []string, children []childStat) error {
	fmt.Fprintln(bw.w, blockSentinel)
	writeDecisionStatsBody(bw.w, history, children)
	return nil
}

// tempDivergence writes one sentinel prefixed divergence block body to a task temp file
func (bw *blockWriter) tempDivergence(history []string, winning []childStat) error {
	fmt.Fprintln(bw.w, blockSentinel)
	writeDivergenceBody(bw.w, history, winning)
	return nil
}

// finalWinningPath writes one fully headed winning path block directly to a final output
func (bw *blockWriter) finalWinningPath(n int64, history []string, playerScore, oppScore int) error {
	fmt.Fprintf(bw.w, "Winning Path #%d\n\n", n)
	for _, h := range history {
		fmt.Fprintln(bw.w, h)
	}
	_, err := fmt.Fprintf(bw.w, "\nFinal Score\n\nPlayer: %d\nOpponent: %d\n\n----------------\n\n", playerScore, oppScore)
	return err
}

// finalDecisionStats writes one decision stats block directly to a final output
func (bw *blockWriter) finalDecisionStats(history []string, children []childStat) error {
	writeDecisionStatsBody(bw.w, history, children)
	return bw.w.Flush()
}

// finalDivergence writes one fully headed divergence block directly to a final output
func (bw *blockWriter) finalDivergence(n int64, history []string, winning []childStat) error {
	fmt.Fprintf(bw.w, "Divergence #%d — position after:\n\n", n)
	writeDivergenceBody(bw.w, history, winning)
	return bw.w.Flush()
}

// writeDecisionStatsBody renders the shared decision stats block body used by temp and final emissions
func writeDecisionStatsBody(w io.Writer, history []string, children []childStat) {
	fmt.Fprintf(w, "Position after:\n\n")
	if len(history) == 0 {
		fmt.Fprintln(w, "(initial position)")
	} else {
		for _, h := range history {
			fmt.Fprintln(w, h)
		}
	}
	fmt.Fprintf(w, "\nPlayer Choices\n\n")
	for i, c := range children {
		if i > 0 {
			fmt.Fprintf(w, "----------------\n\n")
		}
		fmt.Fprintf(w, "%s\n\nWins: %d\nLosses: %d\n\n", c.Desc, c.Wins, c.Losses)
	}
	fmt.Fprintf(w, "================================\n\n")
}

// writeDivergenceBody renders the shared divergence block body used by temp and final emissions
func writeDivergenceBody(w io.Writer, history []string, winning []childStat) {
	if len(history) == 0 {
		fmt.Fprintln(w, "(initial position)")
	} else {
		for _, h := range history {
			fmt.Fprintln(w, h)
		}
	}
	fmt.Fprintf(w, "\nWinning choices here:\n")
	for _, c := range winning {
		fmt.Fprintf(w, "    %s   (wins: %d, losses: %d)\n", c.Desc, c.Wins, c.Losses)
	}
	fmt.Fprintf(w, "\n----------------\n\n")
}

// mergeTempFile streams a task temp file into this final output, consulting decide at each block sentinel
func (bw *blockWriter) mergeTempFile(path string, decide func() (string, bool)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	keep := false
	for sc.Scan() {
		line := sc.Text()
		if line == blockSentinel {
			header, k := decide()
			keep = k
			if keep && header != "" {
				fmt.Fprintf(bw.w, "%s\n\n", header)
			}
			continue
		}
		if keep {
			fmt.Fprintln(bw.w, line)
		}
	}
	return sc.Err()
}

// marker writes a one line suppression notice into a final output
func (bw *blockWriter) marker(msg string) {
	fmt.Fprintf(bw.w, "(... %s ...)\n\n", msg)
}

// flush pushes buffered output to disk
func (bw *blockWriter) flush() error { return bw.w.Flush() }

// size reports the current on disk size after a flush
func (bw *blockWriter) size() (int64, error) {
	if bw.f == nil {
		return 0, nil
	}
	fi, err := bw.f.Stat()
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// close flushes and closes the underlying file
func (bw *blockWriter) close() error {
	if err := bw.w.Flush(); err != nil {
		if bw.f != nil {
			bw.f.Close()
		}
		return err
	}
	if bw.f == nil {
		return nil
	}
	return bw.f.Close()
}

// truncateOutput trims a streamed output file back to its checkpointed size before a resume, accepting a shortened file when the caller expects an external drain
func truncateOutput(path string, size int64, allowDrained bool) error {
	fi, err := os.Stat(path)
	if os.IsNotExist(err) {
		if size == 0 {
			return nil
		}
		if allowDrained {
			fmt.Fprintf(os.Stderr, "%s %s is gone although the checkpoint recorded %d bytes; treating it as externally drained and starting a fresh file\n", logPrefix(codeYellow), path, size)
			return nil
		}
		return fmt.Errorf("cannot resume: %s is missing but the checkpoint recorded %d bytes of output", path, size)
	}
	if err != nil {
		return err
	}
	if fi.Size() < size {
		if allowDrained {
			fmt.Fprintf(os.Stderr, "%s %s holds %d bytes where the checkpoint recorded %d; treating it as externally drained and appending from its current end\n", logPrefix(codeYellow), path, fi.Size(), size)
			return nil
		}
		return fmt.Errorf("cannot resume: %s is smaller (%d bytes) than the checkpoint recorded (%d bytes); the file was modified", path, fi.Size(), size)
	}
	if fi.Size() > size {
		return os.Truncate(path, size)
	}
	return nil
}

// timeDurationFromSeconds converts a float second count into a duration
func timeDurationFromSeconds(s float64) time.Duration {
	return time.Duration(s * float64(time.Second))
}

// capNote annotates an exact count with how much of it is actually listed in a capped output file
func capNote(count, capN int64, unit string) string {
	if capN == 0 || count <= capN {
		return ""
	}
	return fmt.Sprintf("   (%d listed in %s; %d suppressed by cap)", capN, unit, count-capN)
}

// yesNo renders a boolean verdict
func yesNo(b bool) string {
	if b {
		return "YES"
	}
	return "NO"
}

// writeFinalReports produces root_summary.txt and summary.txt and echoes the summary to stdout
func (co *coordinator) writeFinalReports() error {
	truncated := co.truncated.Load()
	interrupted := co.interrupted.Load()
	incomplete := truncated || interrupted
	c := co.agg
	if incomplete {
		c = co.liveCounters()
	}
	rf, err := os.Create(filepath.Join(co.opts.OutDir, "root_summary.txt"))
	if err != nil {
		return err
	}
	rw := bufio.NewWriter(rf)
	fmt.Fprintf(rw, "ROOT DECISION SUMMARY\n\n")
	if truncated {
		fmt.Fprintf(rw, "*** SEARCH TRUNCATED by -stop-after-wins: only the first %d fully completed first moves are shown; all figures are partial. ***\n\n", co.frontier)
	}
	if interrupted {
		fmt.Fprintf(rw, "*** SEARCH INTERRUPTED before completion: only the first %d fully completed first moves are shown; all figures are partial. ***\n\n", co.frontier)
	}
	if co.split.hasPrefix {
		fmt.Fprintf(rw, "(Opponent moved first, deterministically: %s. Entries below are the player's first decision.)\n\n", strings.TrimPrefix(co.split.prefixDesc, "O: "))
	}
	if co.split.trivial {
		fmt.Fprintf(rw, "(The position is already game over; no player decision exists.)\n")
	}
	shown := co.rootTallies
	if incomplete {
		shown = co.rootTallies[:co.frontier]
	}
	for i, cs := range shown {
		if i > 0 {
			fmt.Fprintf(rw, "----------------\n\n")
		}
		fmt.Fprintf(rw, "%s\n\nWins: %d\nLosses: %d\n\n", cs.Desc, cs.Wins, cs.Losses)
	}
	if err := rw.Flush(); err != nil {
		rf.Close()
		return err
	}
	if err := rf.Close(); err != nil {
		return err
	}
	var sb strings.Builder
	el := co.elapsed()
	secs := el.Seconds()
	if secs <= 0 {
		secs = 0.001
	}
	if truncated {
		fmt.Fprintf(&sb, "*** SEARCH TRUNCATED: stopped after %d winning paths (-stop-after-wins). ***\n*** All figures below are partial lower bounds, NOT a complete search. ***\n*** A checkpoint was kept; run again with -resume to continue exhaustively. ***\n\n", c.Wins)
	}
	if interrupted {
		fmt.Fprintf(&sb, "*** SEARCH INCOMPLETE: interrupted before completion. ***\n*** All figures below are partial lower bounds, NOT a complete search. ***\n*** A checkpoint was kept; run again with -resume to continue. ***\n\n")
	}
	fmt.Fprintf(&sb, "OVERALL SUMMARY\n\n")
	fmt.Fprintf(&sb, "Total nodes visited:        %d\n", c.Nodes)
	fmt.Fprintf(&sb, "Complete game paths:        %d\n", c.Terminals)
	fmt.Fprintf(&sb, "Player wins:                %d\n", c.Wins)
	fmt.Fprintf(&sb, "Player losses:              %d\n", c.StrictLosses)
	fmt.Fprintf(&sb, "Draws (count as losses):    %d\n", c.Draws)
	fmt.Fprintf(&sb, "Elapsed runtime:            %s\n", el.Round(time.Millisecond))
	fmt.Fprintf(&sb, "Average nodes per second:   %.0f\n", float64(c.Nodes)/secs)
	fmt.Fprintf(&sb, "Maximum depth reached:      %d\n", co.displayDepth.Load())
	fmt.Fprintf(&sb, "\nWIN PATH ANALYSIS\n\n")
	fmt.Fprintf(&sb, "Total winning paths:                  %d%s\n", c.Wins, capNote(c.Wins, co.opts.MaxWinningPaths, "winning_paths.txt"))
	if incomplete {
		fmt.Fprintf(&sb, "Verdicts:                             NOT DETERMINED (search incomplete; >=%d winning paths proven to exist)\n", c.Wins)
	} else {
		var winningFirsts []childStat
		for _, cs := range co.rootTallies {
			if cs.Wins > 0 {
				winningFirsts = append(winningFirsts, cs)
			}
		}
		fmt.Fprintf(&sb, "Winning first moves:                  %d\n", len(winningFirsts))
		for _, cs := range winningFirsts {
			fmt.Fprintf(&sb, "    %s   (wins: %d, losses: %d)\n", cs.Desc, cs.Wins, cs.Losses)
		}
		fmt.Fprintf(&sb, "Exactly one winning first move:       %s\n", yesNo(len(winningFirsts) == 1))
		fmt.Fprintf(&sb, "Multiple winning continuations:       %s", yesNo(c.Divergences > 0))
		if c.Divergences > 0 {
			fmt.Fprintf(&sb, "   (%d decision node(s) with >=2 winning choices%s)", c.Divergences, capNote(c.Divergences, co.opts.MaxDivergences, "divergences.txt"))
		}
		fmt.Fprintf(&sb, "\n")
		fmt.Fprintf(&sb, "Unique winning path:                    %s\n", yesNo(c.Wins == 1))
		dsCap := co.opts.MaxDecisionStats
		if co.opts.NoDecisionStats {
			dsCap = 0
		}
		fmt.Fprintf(&sb, "Decision nodes with >=1 winning line: %d%s\n", c.StatsEligible, capNote(c.StatsEligible, dsCap, "decision_stats.txt"))
		if c.Wins == 0 {
			fmt.Fprintf(&sb, "\nNOTE: no winning path exists for the player against the selected\nopponent strategy.\n")
		}
	}
	{
		fc := co.agg
		var sb2 strings.Builder
		fmt.Fprintf(&sb2, "\nADDITIONAL STATISTICS\n\n")
		if incomplete {
			fmt.Fprintf(&sb2, "(computed over the %d fully completed first moves only)\n\n", co.frontier)
		}
		if fc.Terminals > 0 {
			fmt.Fprintf(&sb2, "Overall win rate:            %.4f%% of complete paths\n", float64(fc.Wins)/float64(fc.Terminals)*100.0)
			fmt.Fprintf(&sb2, "Losses / draws:              %d (%.4f%%) / %d (%.4f%%)\n", fc.StrictLosses, float64(fc.StrictLosses)/float64(fc.Terminals)*100.0, fc.Draws, float64(fc.Draws)/float64(fc.Terminals)*100.0)
			fmt.Fprintf(&sb2, "Average game length:         %.1f plies\n", float64(fc.SumTermPlies)/float64(fc.Terminals))
		}
		if fc.PlayerNodes > 0 {
			fmt.Fprintf(&sb2, "Avg choices per decision:    %.1f legal moves\n", float64(fc.PlayerMoves)/float64(fc.PlayerNodes))
		}
		if fc.Wins > 0 {
			fmt.Fprintf(&sb2, "Winning line length:         avg %.1f, shortest %d, longest %d plies\n", float64(fc.SumWinPlies)/float64(fc.Wins), fc.MinWinPlies, fc.MaxWinPlies)
			fmt.Fprintf(&sb2, "Winning margin:              narrowest +%d, widest +%d points\n", fc.MinWinMargin, fc.MaxWinMargin)
		}
		var alwaysWin, anyWin []childStat
		for _, cs := range co.rootTallies {
			if cs.Wins > 0 {
				anyWin = append(anyWin, cs)
				if cs.Losses == 0 {
					alwaysWin = append(alwaysWin, cs)
				}
			}
		}
		fmt.Fprintf(&sb2, "First moves that always win: %d\n", len(alwaysWin))
		shownAW := alwaysWin
		if len(shownAW) > 10 {
			shownAW = shownAW[:10]
		}
		for _, cs := range shownAW {
			fmt.Fprintf(&sb2, "    %s   (wins: %d)\n", cs.Desc, cs.Wins)
		}
		if len(alwaysWin) > 10 {
			fmt.Fprintf(&sb2, "    (+%d more — see root_summary.txt)\n", len(alwaysWin)-10)
		}
		if len(anyWin) > 0 {
			sort.SliceStable(anyWin, func(i, j int) bool {
				ri := float64(anyWin[i].Wins) / float64(anyWin[i].Wins+anyWin[i].Losses)
				rj := float64(anyWin[j].Wins) / float64(anyWin[j].Wins+anyWin[j].Losses)
				if ri != rj {
					return ri > rj
				}
				return anyWin[i].Wins > anyWin[j].Wins
			})
			best := anyWin[0]
			fmt.Fprintf(&sb2, "Best first move by win rate: %s   (%.4f%%, wins: %d, losses: %d)\n", best.Desc, float64(best.Wins)/float64(best.Wins+best.Losses)*100.0, best.Wins, best.Losses)
			top := anyWin
			if len(top) > 10 {
				top = top[:10]
			}
			fmt.Fprintf(&sb2, "Top first moves by win rate:\n")
			fmt.Fprintf(&sb2, "    %-4s %-10s %-12s %-12s %s\n", "rank", "win rate", "wins", "losses", "move")
			for i, cs := range top {
				fmt.Fprintf(&sb2, "    %-4d %8.4f%%  %-12d %-12d %s\n", i+1, float64(cs.Wins)/float64(cs.Wins+cs.Losses)*100.0, cs.Wins, cs.Losses, cs.Desc)
			}
		}
		sb.WriteString(sb2.String())
	}
	if c.Divergences > 0 && len(co.sample) > 0 {
		fmt.Fprintf(&sb, "\nDIVERGENCE POINTS (where multiple solution paths split)\n\n")
		fmt.Fprintf(&sb, "Total: %d — full records in divergences.txt. First %d shown:\n\n", c.Divergences, len(co.sample))
		for di, d := range co.sample {
			fmt.Fprintf(&sb, "Divergence #%d — position after:\n\n", di+1)
			if len(d.History) == 0 {
				fmt.Fprintf(&sb, "(initial position)\n")
			} else {
				for _, h := range d.History {
					fmt.Fprintf(&sb, "%s\n", h)
				}
			}
			fmt.Fprintf(&sb, "\nWinning choices here:\n")
			shownChoices := d.Winning
			extra := 0
			if len(shownChoices) > 10 {
				extra = len(shownChoices) - 10
				shownChoices = shownChoices[:10]
			}
			for _, cs := range shownChoices {
				fmt.Fprintf(&sb, "    %s   (wins: %d, losses: %d)\n", cs.Desc, cs.Wins, cs.Losses)
			}
			if extra > 0 {
				fmt.Fprintf(&sb, "    (+%d more winning choices — see divergences.txt)\n", extra)
			}
			fmt.Fprintf(&sb, "\n----------------\n\n")
		}
	} else if !incomplete && c.Wins > 0 && c.Divergences == 0 {
		fmt.Fprintf(&sb, "\nNo divergence points: every winning line is forced after its first move.\n")
	}
	if err := os.WriteFile(filepath.Join(co.opts.OutDir, "summary.txt"), []byte(sb.String()), 0o644); err != nil {
		return err
	}
	fmt.Fprint(os.Stdout, sb.String())
	return nil
}