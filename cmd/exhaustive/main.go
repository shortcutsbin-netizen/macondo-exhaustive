package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"

	"github.com/rs/zerolog"
)

// resolveBaseDir finds the exhaustive home directory that holds the positions and results folders
func resolveBaseDir() string {
	if st, err := os.Stat(filepath.Join("cmd", "exhaustive")); err == nil && st.IsDir() {
		return filepath.Join("cmd", "exhaustive")
	}
	return "."
}

// resolvePositionPath locates a position file as given or in the positions directory, trying the .spos extension when none is given
func resolvePositionPath(base, pos string) string {
	candidates := []string{pos}
	if !filepath.IsAbs(pos) {
		candidates = append(candidates, filepath.Join(base, "positions", pos))
	}
	if filepath.Ext(pos) == "" {
		for _, c := range candidates {
			candidates = append(candidates, c+positionExt)
		}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	if filepath.IsAbs(pos) {
		return pos
	}
	return filepath.Join(base, "positions", pos)
}

// resolveOutDir places relative output directories under the conventional results directory
func resolveOutDir(base, out string) string {
	if filepath.IsAbs(out) {
		return out
	}
	return filepath.Join(base, "results", out)
}

// absOrSelf returns the absolute form of a path, or the path unchanged if it cannot be resolved
func absOrSelf(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// resolveDataPath locates the macondo data directory from the flag, the environment, or the repository layout
func resolveDataPath(flagPath string) (string, error) {
	if flagPath != "" {
		if st, err := os.Stat(flagPath); err == nil && st.IsDir() {
			return absOrSelf(flagPath), nil
		}
		return "", fmt.Errorf("-data-path %q is not an existing directory", flagPath)
	}
	if env := os.Getenv("MACONDO_DATA_PATH"); env != "" {
		if st, err := os.Stat(env); err == nil && st.IsDir() {
			return absOrSelf(env), nil
		}
		fmt.Fprintf(os.Stderr, "%s MACONDO_DATA_PATH is set to %q, which does not exist; auto-detecting the data directory instead\n", logPrefix(codeYellow), env)
	}
	for _, c := range []string{"data", filepath.Join("..", "..", "data")} {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return absOrSelf(c), nil
		}
	}
	return "", fmt.Errorf("cannot locate the macondo data directory: run from the macondo checkout root, or set -data-path / MACONDO_DATA_PATH to <macondo>/data")
}

// parseStopAfterWins reads a -stop-after-wins value, where a leading plus asks for that many winning paths in this run rather than in total
func parseStopAfterWins(arg string) (int64, bool, error) {
	s := strings.TrimSpace(arg)
	relative := strings.HasPrefix(s, "+")
	if relative {
		s = s[1:]
	}
	if s == "" || s[0] == '+' || s[0] == '-' {
		return 0, false, fmt.Errorf("invalid -stop-after-wins %q (use a count like 1000, or +1000 for that many more in this run)", arg)
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("invalid -stop-after-wins %q (use a count like 1000, or +1000 for that many more in this run)", arg)
	}
	return n, relative, nil
}

// printUsage renders the flag reference table and sample invocations for the help output
func printUsage() {
	w := os.Stderr
	fmt.Fprintf(w, "exhaustive — exhaustive Scrabble endgame search\n\n")
	fmt.Fprintf(w, "Explores every legal sequence of player decisions from an endgame position and\nreports every path to a player win, with per-decision statistics and divergence points.\n\n")
	fmt.Fprintf(w, "USAGE\n  exhaustive -pos <file> [flags]\n  exhaustive -build [file]\n\n")
	fmt.Fprintf(w, "FLAGS\n")
	rows := [][3]string{
		{"-pos <file>", "(required)", "Position file; bare names resolve to positions/<file>, and .spos may be left off"},
		{"-build [file]", "", "Open the position builder in the browser, filled in from file if given; exits when it closes"},
		{"-outdir <dir>", "<position name>", "Output directory; relative names go under results/<dir>"},
		{"-opponent-strategy <s>", "equity", "How the opponent picks its move: equity|highscore|leave|endgame|preendgame"},
		{"-lexicon <name>", "NWL23", "Lexicon; matching .kwg must be in <data path>/lexica"},
		{"-letterdist <name>", "english", "Base letter distribution (supplies tile scores)"},
		{"-custom-letterdist <b>", "false", "true|false: derive tile counts from the position itself"},
		{"-data-path <dir>", "auto-detected", "Macondo data directory (auto-detected from the macondo root when omitted)"},
		{"-workers <n>", "0 (all cores)", "Parallel search workers"},
		{"-stop-after-wins <n>", "0 (off)", "Stop once n winning paths are found; +n means n more in this run"},
		{"-log-frequency <n>", "60", "Progress line every n seconds (0 = off)"},
		{"-checkpoint <file>", "<outdir>/checkpoint.json", "Checkpoint file path"},
		{"-checkpoint-every <n>", "500000000", "Checkpoint roughly every n nodes (0 = only on interrupt)"},
		{"-resume", "off", "Resume from an existing checkpoint"},
		{"-allow-drained-listing", "off", "On -resume, accept a winning_paths.txt shortened by an outside tool"},
		{"-max-winning-paths <n>", "10000", "Cap on paths listed in winning_paths.txt (0 = unlimited); counts stay exact"},
		{"-max-decision-stats <n>", "10000", "Cap on blocks listed in decision_stats.txt (0 = unlimited); counts stay exact"},
		{"-no-decision-stats", "off", "Skip decision_stats.txt entirely; counts stay exact"},
		{"-max-divergences <n>", "10000", "Cap on records listed in divergences.txt (0 = unlimited); counts stay exact"},
		{"-exchange-min-in-bag <n>", "7", "Minimum bag tiles for exchanges to be legal (7 = standard rules)"},
		{"-allow-incomplete-bag", "off", "Only with -custom-letterdist false: force-empty a leftover bag"},
		{"-max-depth <n>", "128", "Hard safety limit on search depth"},
		{"-gogc <n>", "400", "Go GC target percentage"},
		{"-mem-limit-mb <n>", "0 (off)", "Soft Go memory limit"},
		{"-macondo-log <level>", "warn", "Macondo log level: trace|debug|info|warn|error"},
		{"-visualize", "off", "After the search, build and open the interactive explorer without prompting"},
		{"-no-visualize", "off", "Never offer or build the interactive explorer"},
		{"-no-color", "off", "Disable colored log output"},
		{"-oppcache-mb <MB>", "32", "Per worker opponent reply cache size in MB; 0 disables (empty bag positions only)"},
		{"-help", "", "Show this help"},
	}
	for _, r := range rows {
		fmt.Fprintf(w, "  %-26s %-26s %s\n", r[0], r[1], r[2])
	}
	fmt.Fprintf(w, "\nEXAMPLES\n")
	examples := [][2]string{
		{"exhaustive -build", "Open the position builder on an empty board and save positions to positions/"},
		{"exhaustive -build puzzle.spos", "Open positions/puzzle.spos in the position builder to edit it"},
		{"exhaustive -pos puzzle.spos", "Exhaustively search positions/puzzle.spos and report every winning path"},
		{"exhaustive -pos puzzle.spos -stop-after-wins 1", "Search puzzle.spos until a win path is found"},
		{"exhaustive -pos puzzle.spos -resume", "Resume a paused or interrupted search on puzzle.spos"},
		{"exhaustive -pos puzzle.spos -resume -stop-after-wins +1000000 -allow-drained-listing", "Continue in slices: stop after a million more winning paths, accepting a listing an outside tool has drained"},
		{"exhaustive -pos puzzle.spos -visualize", "Search puzzle.spos, then build and open the interactive path explorer without asking"},
		{"exhaustive -pos puzzle.spos -log-frequency 30 -workers 8 -outdir test_results -checkpoint-every 1000000000", "Search with 8 workers, log every 30 seconds, output to results/test_results, checkpoint every 1B nodes"},
		{"exhaustive -pos puzzle.spos -stop-after-wins 1 -opponent-strategy highscore", "Search until a win path is found where the opponent always plays the highest scoring word available"},
		{"exhaustive -pos puzzle.spos -stop-after-wins 2", "Test whether a puzzle's winning path is unique (a second win disproves it in seconds)"},
		{"exhaustive -pos endgame.spos -exchange-min-in-bag 1", "Search a bag position where exchanging is legal with any tiles left in the bag"},
		{"exhaustive -pos puzzle.spos -custom-letterdist true", "Accept a non-standard tile set by deriving tile counts from the position"},
		{"exhaustive -pos puzzle.spos -no-color -log-frequency 300 2> search.log", "Run with plain text logs every 5 minutes redirected to a file"},
	}
	for _, ex := range examples {
		fmt.Fprintf(w, "  %s\n      %s\n\n", ex[1], ex[0])
	}
	fmt.Fprintf(w, "Outputs: summary.txt, root_summary.txt, winning_paths.txt, decision_stats.txt, divergences.txt\nSee the README for the position file format and full documentation.\n")
}

func main() {
	var (
		posFile         = flag.String("pos", "", "path to the position file (required)")
		strategy        = flag.String("opponent-strategy", "equity", "opponent move selection: equity|highscore|leave|endgame|preendgame")
		lexicon         = flag.String("lexicon", "NWL23", "lexicon name (a matching .kwg must be installed in the macondo data dir)")
		letterDist      = flag.String("letterdist", "english", "base letter distribution name (supplies tile scores)")
		customDistArg   = flag.String("custom-letterdist", "false", "true|false: derive tile counts from the position itself so non-standard tile sets are accepted")
		dataPath        = flag.String("data-path", "", "macondo data directory; when omitted, uses MACONDO_DATA_PATH if valid, else auto-detects data/ from the macondo root")
		logFrequency    = flag.Int64("log-frequency", 60, "print a progress line every N seconds (0 = off)")
		outDir          = flag.String("outdir", "", "directory for output files (default: the position file's base name)")
		checkpointFile  = flag.String("checkpoint", "", "checkpoint file path (default: <outdir>/checkpoint.json)")
		checkpointN     = flag.Int64("checkpoint-every", 500_000_000, "write a checkpoint roughly every N nodes (0 = only on interrupt)")
		resume          = flag.Bool("resume", false, "resume from an existing checkpoint")
		maxDepth        = flag.Int("max-depth", defaultMaxDepth, "hard safety limit on search depth")
		allowIncomplete = flag.Bool("allow-incomplete-bag", false, "with -custom-letterdist false, permit positions that don't use the full distribution by force emptying the bag")
		maxWinPaths     = flag.Int64("max-winning-paths", 10000, "cap on winning path blocks written to winning_paths.txt (0 = unlimited); counting is always exact")
		maxStats        = flag.Int64("max-decision-stats", 10000, "cap on decision stats blocks written to decision_stats.txt (0 = unlimited); counting is always exact")
		maxDivs         = flag.Int64("max-divergences", 10000, "cap on divergence records written to divergences.txt (0 = unlimited); counting is always exact")
		stopAfterArg    = flag.String("stop-after-wins", "0", "stop the entire search once this many winning paths are found (0 = off, +n = n more in this run); reports are marked TRUNCATED and the checkpoint is kept for -resume")
		allowDrained    = flag.Bool("allow-drained-listing", false, "on -resume, accept a winning_paths.txt that an outside tool has shortened instead of refusing to continue")
		noDecisionStats = flag.Bool("no-decision-stats", false, "skip recording decision_stats.txt entirely; every count stays exact")
		visualize       = flag.Bool("visualize", false, "after the search, build and open the interactive explorer without prompting")
		noVisualize     = flag.Bool("no-visualize", false, "never offer or build the interactive explorer")
		workers         = flag.Int("workers", 0, "number of parallel search workers (0 = all cpu cores)")
		exchangeMin     = flag.Int("exchange-min-in-bag", 7, "minimum tiles that must remain in the bag for exchanges to be legal (7 = standard rules; 1 = any non-empty bag)")
		memLimitMB      = flag.Int64("mem-limit-mb", 0, "soft Go memory limit in MB (0 = off)")
		gogc            = flag.Int("gogc", 400, "Go garbage collector target percentage; higher trades a little memory for speed")
		macondoLog      = flag.String("macondo-log", "warn", "macondo/zerolog log level: trace|debug|info|warn|error")
		noColor         = flag.Bool("no-color", false, "disable colored log output")
		build           = flag.Bool("build", false, "open the position builder in the browser, filled in from the position file named after it if any, and exit when it closes")
		oppCacheMB      = flag.Int("oppcache-mb", 32, "per worker opponent reply cache size in MB, 0 disables; used only for empty bag positions")
	)
	flag.Usage = printUsage
	flag.Parse()
	initColors(*noColor)
	if *build {
		if *posFile != "" {
			fmt.Fprintf(os.Stderr, "%s -build takes the file to open directly (exhaustive -build <file>); -pos is not used with it\n", logPrefix(codeRed))
			os.Exit(2)
		}
		if flag.NArg() > 1 {
			fmt.Fprintf(os.Stderr, "%s -build takes at most one position file, placed after every other flag: %q\n", logPrefix(codeRed), strings.Join(flag.Args(), " "))
			os.Exit(2)
		}
		os.Exit(runBuilder(resolveBaseDir(), flag.Arg(0)))
	}
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "%s unexpected arguments after flags: %q — the switch flags -resume, -allow-incomplete-bag, -allow-drained-listing, -no-decision-stats, -visualize, -no-visualize, and -no-color take no value; remove the value or use the -flag=false form\n", logPrefix(codeRed), strings.Join(flag.Args(), " "))
		os.Exit(2)
	}
	if *visualize && *noVisualize {
		fmt.Fprintf(os.Stderr, "%s -visualize and -no-visualize cannot both be given\n", logPrefix(codeRed))
		os.Exit(2)
	}
	stopAfterWins, stopRelative, serr := parseStopAfterWins(*stopAfterArg)
	if serr != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", logPrefix(codeRed), serr)
		os.Exit(2)
	}
	if *posFile == "" {
		fmt.Fprintf(os.Stderr, "%s -pos is required (run with -help for usage)\n", logPrefix(codeRed))
		os.Exit(2)
	}
	customDist, cerr := strconv.ParseBool(*customDistArg)
	if cerr != nil {
		fmt.Fprintf(os.Stderr, "%s invalid -custom-letterdist %q (valid: true|false)\n", logPrefix(codeRed), *customDistArg)
		os.Exit(2)
	}
	valid := false
	for _, s := range opponentStrategies {
		if *strategy == s {
			valid = true
		}
	}
	if !valid {
		fmt.Fprintf(os.Stderr, "%s unknown -opponent-strategy %q (valid: %s)\n", logPrefix(codeRed), *strategy, strings.Join(opponentStrategies, "|"))
		os.Exit(2)
	}
	dataDir, derr := resolveDataPath(*dataPath)
	if derr != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", logPrefix(codeRed), derr)
		os.Exit(1)
	}
	os.Setenv("MACONDO_DATA_PATH", dataDir)
	base := resolveBaseDir()
	resolvedPos := resolvePositionPath(base, *posFile)
	if *outDir == "" {
		name := filepath.Base(resolvedPos)
		*outDir = strings.TrimSuffix(name, filepath.Ext(name))
	}
	resolvedOut := resolveOutDir(base, *outDir)
	if err := os.MkdirAll(resolvedOut, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "%s creating output directory %s: %v\n", logPrefix(codeRed), resolvedOut, err)
		os.Exit(1)
	}
	if *checkpointFile == "" {
		*checkpointFile = filepath.Join(resolvedOut, "checkpoint.json")
	}
	if *gogc > 0 {
		debug.SetGCPercent(*gogc)
	}
	if *memLimitMB > 0 {
		debug.SetMemoryLimit(*memLimitMB << 20)
	}
	if lvl, err := zerolog.ParseLevel(*macondoLog); err == nil {
		zerolog.SetGlobalLevel(lvl)
	}
	effectiveWorkers := *workers
	if effectiveWorkers <= 0 {
		effectiveWorkers = runtime.NumCPU()
	}
	settings := []string{
		flagValue("pos", resolvedPos),
		flagValue("outdir", resolvedOut),
		flagValue("data-path", dataDir),
		flagValue("opponent-strategy", *strategy),
		flagValue("lexicon", *lexicon),
		flagValue("letterdist", *letterDist),
		flagValue("custom-letterdist", customDist),
		flagValue("workers", effectiveWorkers),
		flagValue("oppcache-mb", *oppCacheMB),
		flagValue("log-frequency", *logFrequency),
		flagValue("checkpoint-every", *checkpointN),
		flagValue("stop-after-wins", *stopAfterArg),
		flagValue("max-winning-paths", *maxWinPaths),
		flagValue("max-decision-stats", *maxStats),
		flagValue("max-divergences", *maxDivs),
		flagValue("no-decision-stats", *noDecisionStats),
		flagValue("resume", *resume),
		flagValue("allow-drained-listing", *allowDrained),
		flagValue("visualize", *visualize),
		flagValue("no-visualize", *noVisualize),
	}
	fmt.Fprintf(os.Stderr, "%s starting exhaustive search | %s\n", logPrefix(codePurple), strings.Join(settings, " "))
	pos, err := parsePositionFile(resolvedPos)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", logPrefix(codeRed), err)
		os.Exit(1)
	}
	opts := Options{
		LogFrequency:          *logFrequency,
		CheckpointFile:        *checkpointFile,
		CheckpointEvery:       *checkpointN,
		MaxDepth:              *maxDepth,
		OutDir:                resolvedOut,
		MaxWinningPaths:       *maxWinPaths,
		MaxDecisionStats:      *maxStats,
		MaxDivergences:        *maxDivs,
		StopAfterWins:         stopAfterWins,
		StopAfterWinsRelative: stopRelative,
		Workers:               *workers,
		Strategy:              *strategy,
		OppCacheMB:            *oppCacheMB,
		Lexicon:               *lexicon,
		LetterDist:            *letterDist,
		CustomDist:            customDist,
		AllowIncomplete:       *allowIncomplete,
		ExchangeMin:           *exchangeMin,
		AllowDrainedListing:   *allowDrained,
		NoDecisionStats:       *noDecisionStats,
		PosPath:               resolvedPos,
		VisualizeAuto:         *visualize,
		VisualizeOffer:        !*visualize && !*noVisualize && isInteractive(),
	}
	co := newCoordinator(pos, pos.hash(*lexicon, *letterDist, *strategy, customDist), opts)
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		fmt.Fprintf(os.Stderr, "%s interrupt received; stopping workers and writing checkpoint (send again to abort immediately)\n", logPrefix(codeRed))
		co.requestInterrupt()
		<-sigCh
		os.Exit(131)
	}()
	runErr := co.run(*resume)
	if runErr != nil {
		if errors.Is(runErr, errInterrupted) {
			os.Exit(130)
		}
		fmt.Fprintf(os.Stderr, "%s %v\n", logPrefix(codeRed), runErr)
		os.Exit(1)
	}
}