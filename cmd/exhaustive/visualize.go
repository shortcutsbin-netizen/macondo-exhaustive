package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// readLine reads one line from standard input, reporting end of input as an error
func readLine() (string, error) {
	sc := bufio.NewScanner(os.Stdin)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("end of input")
	}
	return strings.TrimSpace(sc.Text()), nil
}

// promptYesNo asks a question on the current line and keeps asking until the answer is yes or no
func promptYesNo(question string) (bool, error) {
	for {
		fmt.Fprintf(os.Stderr, "%s %s (y/n): ", logPrefix(codeOrange), question)
		line, err := readLine()
		if err != nil {
			fmt.Fprintln(os.Stderr)
			return false, err
		}
		switch strings.ToLower(line) {
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
	}
}

// humanBytes renders a byte count in the largest unit that keeps it readable
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTP"[exp])
}

// openInBrowser hands a local file to the system's default browser
func openInBrowser(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	return openTarget(abs)
}

// openTarget asks the system to open a file or web address in the default browser
func openTarget(target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	case "darwin":
		cmd = exec.Command("open", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	return cmd.Start()
}

// offerVisualization builds the interactive explorer after a completed search, prompting first unless it was requested outright
func (co *coordinator) offerVisualization() {
	if !co.opts.VisualizeAuto && !co.opts.VisualizeOffer {
		return
	}
	listed := co.wpListed.Load()
	if listed == 0 {
		return
	}
	input := co.finalPaths()[0]
	fi, err := os.Stat(input)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s cannot build the explorer: %v\n", logPrefix(codeYellow), err)
		return
	}
	fmt.Fprintf(os.Stderr, "%s winning_paths.txt lists %d winning paths (%s)\n", logPrefix(codeCyan), listed, humanBytes(fi.Size()))
	fmt.Fprintf(os.Stderr, "%s positions with very large winning path counts can take a long time to load and may exhaust memory in the browser\n", logPrefix(codeYellow))
	if reason := co.partialListingReason(); reason != "" {
		fmt.Fprintf(os.Stderr, "%s the listing is partial (%s), so the explorer covers only part of the search\n", logPrefix(codeYellow), reason)
	}
	if !co.opts.VisualizeAuto {
		yes, err := promptYesNo("generate the interactive path visualization?")
		if err != nil || !yes {
			return
		}
	}
	output := filepath.Join(co.opts.OutDir, "paths_visualized.html")
	fmt.Fprintf(os.Stderr, "%s building the explorer\n", logPrefix(codeCyan))
	paths, err := writeExplorer(input, co.pos, filepath.Base(co.opts.PosPath), output)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s could not build the explorer: %v\n", logPrefix(codeYellow), err)
		return
	}
	fmt.Fprintf(os.Stderr, "%s explorer for %d winning paths written to %s\n", logPrefix(codeGreen), paths, output)
	if err := openInBrowser(output); err != nil {
		fmt.Fprintf(os.Stderr, "%s could not open a browser (%v); open %s by hand\n", logPrefix(codeYellow), err, output)
	}
}

// partialListingReason names why the winning path listing covers less than the whole search, or returns empty when it is complete
func (co *coordinator) partialListingReason() string {
	var reasons []string
	if co.truncated.Load() {
		reasons = append(reasons, "the run stopped at -stop-after-wins")
	}
	if co.opts.AllowDrainedListing {
		reasons = append(reasons, "-allow-drained-listing was given, so the file holds only what was appended since the last drain")
	}
	if co.opts.MaxWinningPaths != 0 && co.wpListed.Load() >= co.opts.MaxWinningPaths {
		reasons = append(reasons, "the -max-winning-paths cap was reached")
	}
	return strings.Join(reasons, "; ")
}
