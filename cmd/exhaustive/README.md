# exhaustive — Exhaustive Scrabble Endgame Search

`exhaustive` searches a Scrabble endgame position exhaustively and reports **every path to a player win**. It enumerates every legal sequence of player decisions — every placement, direction, blank designation, exchange, and every possible tile draw — against an opponent that follows a configurable move-selection strategy. It then reports each winning line move by move, win/loss statistics for every decision the player could face, and every point where winning lines diverge, and can open the winning lines in an interactive board explorer in your browser. A position builder, also in the browser, lets you set up a position by typing it onto a board.

It is built as a command inside the [Macondo](https://github.com/domino14/macondo) crossword game engine, which supplies all rules behavior: legal move generation, scoring, tile drawing, play-out bonuses, and game-ending conditions.

---

## 1. The package

This README sits in `cmd/exhaustive/`, inside a complete, ready-to-run package. Nothing needs to be installed or built. **The package folder** is two levels up from here: the folder that holds `exhaustive.exe` and `data/`. Every path in this document is relative to the package folder.

| Path | What it is |
|---|---|
| `exhaustive.exe` | The program, built for 64-bit Windows. |
| `data/` | Macondo's game data: letter distributions, strategy files, and the word list. |
| `data/lexica/gaddag/NWL23.kwg` | The NWL23 word list. It is the only word list included. |
| `cmd/exhaustive/positions/` | Where position files go, next to this README. `position_template.spos` is a commented starting point. |
| `cmd/exhaustive/results/` | Where each run's output is written. Created on the first run. |
| `cmd/exhaustive/*.go` | The program's source, for building it yourself if you need to (§10). |
| everything else | Macondo's source, needed only for building from source. |

**Run the program from the package folder**, not from `cmd/exhaustive/`. That is how it finds its data and your position files with no configuration.

---

## 2. Running

`exhaustive` is a command-line program. Open a terminal in the package folder: in File Explorer, open the folder holding `exhaustive.exe`, click the address bar, type `powershell`, and press Enter. Then:

```powershell
.\exhaustive.exe -pos puzzle.spos                  # PowerShell or Windows Terminal
exhaustive.exe -pos puzzle.spos                    # Command Prompt
./exhaustive.exe -pos puzzle.spos                  # Git Bash
```

Double-clicking `exhaustive.exe` opens a window that closes immediately, because the program needs a position to search. To set a position up first, run `.\exhaustive.exe -build` (§3.4).

Results are written to **`cmd/exhaustive/results/<outdir>/`**. If `-outdir` isn't given, it defaults to the position file's base name — searching `puzzle.spos` writes to `cmd/exhaustive/results/puzzle/`. Run `.\exhaustive.exe -help` for the flag table and sample invocations at the command line.

### 2.1 All flags

| Flag | Values | Default | Meaning |
|---|---|---|---|
| `-pos` | file path | *(required)* | Position file. A bare name is looked for as given, then in `cmd/exhaustive/positions/`; a name with no extension also tries `.spos`, so `-pos puzzle` finds `puzzle.spos`. |
| `-build` | optional file path | | Open the position builder instead of searching (§3.4). A file named after it opens in the builder, found the same way as for `-pos`. Not used with `-pos`. |
| `-outdir` | directory name | position's base name | Output directory; relative names go under `cmd/exhaustive/results/`. |
| `-opponent-strategy` | `equity` \| `highscore` \| `leave` \| `endgame` \| `preendgame` | `equity` | How the opponent selects its move (§4). |
| `-lexicon` | lexicon name | `NWL23` | Word list. A matching `<name>.kwg` must be in `data/lexica/gaddag/`. |
| `-letterdist` | distribution name | `english` | Base letter distribution; supplies the tile scores and, by default, the tile counts. |
| `-custom-letterdist` | `true` \| `false` | `false` | Derive tile *counts* from the position itself instead of enforcing the standard set (§3.1). |
| `-data-path` | directory | auto-detected | Macondo data directory (§2.4). |
| `-workers` | integer ≥ 0 | `0` (all cores) | Number of parallel search workers. |
| `-log-frequency` | integer ≥ 0 (seconds) | `60` | Progress line every N seconds (`0` = off). |
| `-checkpoint` | file path | `<outdir>/checkpoint.json` | Checkpoint file path. |
| `-checkpoint-every` | integer ≥ 0 | `500000000` | Checkpoint roughly every N nodes (`0` = only on interrupt). |
| `-resume` | switch | off | Resume from an existing checkpoint (§7). |
| `-stop-after-wins` | integer ≥ 0, optionally `+`-prefixed | `0` (off) | Stop the whole search once N winning paths are found; reports are marked TRUNCATED and the checkpoint is kept. `+N` means N *more* in this run rather than N in total (§7.1). |
| `-allow-drained-listing` | switch | off | On `-resume`, accept a `winning_paths.txt` that has been shortened or removed since the checkpoint (§7.2). |
| `-max-winning-paths` | integer ≥ 0 | `10000` | Cap on paths *listed* in `winning_paths.txt` (`0` = unlimited). Counts stay exact. |
| `-max-decision-stats` | integer ≥ 0 | `10000` | Cap on blocks *listed* in `decision_stats.txt` (`0` = unlimited). Counts stay exact. |
| `-no-decision-stats` | switch | off | Skip `decision_stats.txt` entirely. Every count, including the decision-node total in `summary.txt`, stays exact. |
| `-max-divergences` | integer ≥ 0 | `10000` | Cap on records *listed* in `divergences.txt` (`0` = unlimited). Counts stay exact. |
| `-exchange-min-in-bag` | integer ≥ 1 | `7` | Minimum bag tiles for exchanges to be legal (`7` = standard rules, `1` = any non-empty bag). |
| `-allow-incomplete-bag` | switch | off | Only with `-custom-letterdist false`: force-empty a leftover bag instead of refusing (§3.1). |
| `-max-depth` | integer | `128` | Hard safety limit on search depth. |
| `-gogc` | integer | `400` | Go garbage collector target percentage. |
| `-mem-limit-mb` | integer ≥ 0 | `0` (off) | Soft Go memory limit in MB. |
| `-oppcache-mb` | megabytes | `32` | Per-worker opponent reply cache; `0` disables. Empty-bag positions only. Identical results either way (§8). |
| `-macondo-log` | `trace` \| `debug` \| `info` \| `warn` \| `error` | `warn` | Macondo's internal log level. |
| `-visualize` | switch | off | After the search, build the interactive explorer and open it without asking (§9). |
| `-no-visualize` | switch | off | Never offer or build the interactive explorer. |
| `-no-color` | switch | off | Disable colored log output. |
| `-help` | switch | | Print the flag table and sample invocations. |

Flags that take a value accept either `-flag value` or `-flag=value`. The switches — `-resume`, `-allow-drained-listing`, `-no-decision-stats`, `-allow-incomplete-bag`, `-visualize`, `-no-visualize`, `-no-color` — take **no value**. Giving one a value (`-resume true`) would make the flag parser silently discard every flag after it, so the program detects leftover arguments and exits with an error rather than running with the wrong settings. `-custom-letterdist` is not a switch: it always takes `true` or `false`. `-build` is a switch that may be followed by one position file name, after every other flag.

### 2.2 Sample invocations

```powershell
# Set up a new position in the builder
.\exhaustive.exe -build

# Open positions/puzzle.spos in the builder to change it
.\exhaustive.exe -build puzzle.spos

# Search positions/puzzle.spos and report every winning path
.\exhaustive.exe -pos puzzle.spos

# Stop as soon as one winning path is found
.\exhaustive.exe -pos puzzle.spos -stop-after-wins 1

# Check whether a winning path is unique: a second win disproves it quickly
.\exhaustive.exe -pos puzzle.spos -stop-after-wins 2

# An opponent that always plays its highest-scoring word
.\exhaustive.exe -pos puzzle.spos -opponent-strategy highscore

# A position whose tiles don't add up to a standard set
.\exhaustive.exe -pos puzzle.spos -custom-letterdist true

# A bag position where exchanging is legal with any tiles left in the bag
.\exhaustive.exe -pos endgame.spos -exchange-min-in-bag 1

# List every winning path, not just the first 10,000
.\exhaustive.exe -pos puzzle.spos -max-winning-paths 0

# Search, then build and open the explorer without being asked
.\exhaustive.exe -pos puzzle.spos -visualize

# Resume a paused or interrupted search
.\exhaustive.exe -pos puzzle.spos -resume

# 8 workers, a progress line every 30 seconds, output to results/test_results
.\exhaustive.exe -pos puzzle.spos -workers 8 -log-frequency 30 -outdir test_results

# Plain-text logs every five minutes, saved to a file
.\exhaustive.exe -pos puzzle.spos -no-color -log-frequency 300 2> search.log
```

### 2.3 Reading the console

On start, a purple banner lists the effective settings, including the resolved `data-path`. Cyan lines announce the search start and the reporting cadence. During the search, orange progress lines print every `-log-frequency` seconds:

```
[ exhaustive ] nodes      512345678 |   12.345% | eta   1h02m03s | roots   354/2966 | elapsed    59m46s |   1893203 n/s |   1902110 now | terminals      416500055 | wins      390426222 | win  93.74% | depth  11 | mem    38MB
```

- `%` and `eta` are estimates. At startup the program probes every first move with a shallow lookahead to estimate how much work each subtree represents, and weights progress by that. The estimate firms up as subtrees complete.
- `roots a/b` is how many of the player's first moves are fully searched.
- `n/s` is the average rate since the start; `now` is the rate over the last interval.
- `win` is the share of complete game paths so far that the player won.

On large positions, long stretches where `roots` stays put, `now` drops to `0`, and the `eta` grows are normal: one very large first move is still being searched while the rest wait behind it. The run is not stuck.

Press **Ctrl-C once** to stop gracefully: workers halt, a checkpoint is written, and reports are written marked INCOMPLETE. Continue later with `-resume`. Press Ctrl-C twice to abort immediately.

### 2.4 The data directory

Run from the package folder and the data directory is found automatically; the startup banner shows which one is in use. The lookup order is the `-data-path` flag, then the `MACONDO_DATA_PATH` environment variable if it names an existing directory, then `data` in the current folder.

To run from anywhere else, point at the package folder's `data` directory:

```powershell
.\exhaustive.exe -pos C:\puzzles\puzzle.spos -data-path C:\path\to\package\data
```

---

## 3. Position files

Position files are plain text with the `.spos` extension. Put them in `cmd/exhaustive/positions/` and pass the bare file name to `-pos`. The position builder (§3.4) writes them for you, or write them by hand in any text editor; in Notepad, choose **All files** in the Open dialog to see them. A file with any other extension, such as `.txt`, is read the same way. Files saved as UTF-8, with or without a byte-order mark, or as UTF-16 (Notepad's "Unicode", or PowerShell's `>` redirection) are all accepted.

Section headers are case-insensitive, blank lines are ignored, and a line starting with `#` is a comment.

```
Board:
...............
...............
...............
...............
...............
......C........
......A........
....HORN.......
......T........
...............
...............
...............
...............
...............
...............

Player Rack:
AEINRST

Opponent Rack:
QUIZ?BD

Bag:
EIOULNR

Player Score:
310

Opponent Score:
335

Turn:
PLAYER
```

| Section | Content |
|---|---|
| `Board:` | Exactly 15 rows of 15 characters. `.` is an empty square, `A`–`Z` a tile, and `a`–`z` a blank standing for that letter. Rows run 1–15 top to bottom; columns A–O left to right. |
| `Player Rack:` / `Opponent Rack:` | 1–7 tiles: `A`–`Z`, plus `?` for an undesignated blank. |
| `Bag:` | **Optional.** Tiles still in the bag, in any order; the bag is unordered. Omit it for an empty-bag endgame. May span several lines. |
| `Player Score:` / `Opponent Score:` | Non-negative integers: the scores *before* any move is made from this position. |
| `Turn:` | `PLAYER` or `OPPONENT`. |

The player is always the side being searched. `Turn:` only says who moves first.

### 3.1 Tile accounting

By default (`-custom-letterdist false`) the standard distribution named by `-letterdist` is enforced: the board, both racks and the bag together must account for **exactly** the full tile set. If they don't, the program stops with an error. With `-allow-incomplete-bag`, a position that leaves tiles unaccounted for is accepted by treating the bag as empty.

`-custom-letterdist true` instead **derives the tile set from the position itself**. The tiles on the board, on both racks, and in the `Bag:` section become the game's distribution, with tile scores taken from `-letterdist`. Positions with extra or missing copies of letters relative to a standard set are accepted as they are, and the bag holds exactly what `Bag:` lists. The program writes a temporary distribution file named `exhaustive-<hash>` into `data/letterdistributions/` for the run and removes it afterwards; the startup log names it and its tile total.

### 3.2 How the bag works

Tile draws are chance events, and the search treats them exhaustively: **after any play or exchange that draws tiles, every distinct set of tiles that could come out of the bag is searched as its own branch.** With `A B C` in the bag and one tile played, three branches follow: drew A, drew B, drew C. Identical tiles give identical positions, so with `A A B` in the bag one draw gives two branches. The opponent's draws branch the same way. Winning lines show the tiles drawn on each move, e.g. `P: 8D RETA.N +68 (drew QI)`.

With tiles in the bag, standard rules apply throughout: plays draw replacements, playing out only ends the game once the bag is empty, and six consecutive scoreless turns end the game with each side's rack subtracted. Draw branching multiplies the tree quickly, so bag positions are best kept to a few tiles.

### 3.3 Exchanges and passes

Exchanges are legal for both sides whenever the bag holds at least `-exchange-min-in-bag` tiles (default 7, the standard rule). Every distinct exchange is a separate branch for the player, and each one then branches over its possible draws. With an empty bag there are no draws and no exchanges. Neither side ever passes voluntarily; a side passes only when it has no legal move.

### 3.4 The position builder

```powershell
.\exhaustive.exe -build                    # start on an empty board
.\exhaustive.exe -build puzzle.spos        # open an existing position to change it
```

`-build` opens a page in your browser for setting up a position, then exits when you close it. It writes position files; it doesn't search them. The page shows a full board with premium squares, both racks, the bag, the scores and who moves first, with the position file it will save underneath.

| To | Do this |
|---|---|
| Place tiles | Click a square and type. The arrow on the square shows which way typing runs; **Enter**, or clicking the same square again, turns it. |
| Place a blank | **Shift**+letter, or **?** then the letter, or **Next tile is a blank**. Blanks show as lowercase blue letters. |
| Clear squares | **Space** or **.** clears a square and moves on, **Backspace** clears the one before, **Delete** clears the one under the cursor. |
| Fill the racks and bag | **Tab** moves between board, your rack, their rack and the bag; type tiles there, with **?** for a blank. Click a tile to remove it. **Fill with unseen tiles** puts every tile not yet placed into the bag; **Empty the bag** clears it for an empty-bag endgame. |
| Undo | **Ctrl+Z** undoes, **Ctrl+Y** or **Ctrl+Shift+Z** redoes. Opening a file and **Clear board** can be undone too. |
| Save | Give the position a name and choose **Save** (or **Ctrl+S**). It is written to `cmd/exhaustive/positions/<name>.spos`, and the page and the console both show the `-pos` command that searches it. Saving over an existing file asks first. |
| Open another position | **Open a saved position** lists the `.spos` and `.txt` files in `cmd/exhaustive/positions/`. |
| Finish | **Close builder**. If there are changes that aren't saved, the page asks first. Closing the browser tab, or pressing Ctrl-C in the console, also ends the program. |

**Nothing is checked in the builder.** It writes whatever is on the board, including words that aren't in the word list and racks of more than seven tiles from a file that had them, and the program checks the position only when it searches it. **Unseen tiles** counts what remains of the standard English set, and a red count marks a tile used more times than that set has; a position like that needs `-custom-letterdist true` (§3.1).

The page is served by the program itself, on an address only your own machine can reach, and stops working when the program exits. If no browser opens, the console prints the address to open by hand.

---

## 4. The opponent

The player's side is searched exhaustively. The opponent plays **one** move per turn, chosen by `-opponent-strategy`:

| Value | Opponent behavior |
|---|---|
| `equity` *(default)* | Macondo's standard static evaluation: score plus leave value plus placement adjustments. Exchanges compete as candidates when legal. Uses the strategy data for the chosen lexicon in `data/strategy/`. |
| `highscore` | Always the highest-scoring play. Exchanges only when it has no legal play and exchanging is legal; otherwise passes. |
| `leave` | Score plus exhaustive leave value only. Exchanges compete when legal. |
| `endgame` | Leave-based equity plus Macondo's endgame adjustment. Exchanges compete when legal. |
| `preendgame` | Leave-based equity plus Macondo's pre-endgame adjustment. Exchanges compete when legal. |

Whatever the strategy, ties are broken by a fixed chain: higher score, plays before exchanges, alphabetically earlier formed word (a blank compares as the letter it stands for), earlier square (row, then column), horizontal before vertical, then a final fixed key. The opponent's choice, and therefore the whole search, is fully reproducible.

---

## 5. Search rules

- **The player's tree is exhaustive.** Every legal placement, direction, blank designation and (with a bag) distinct exchange is its own branch, and every possible draw after it is a further branch. No two histories are merged, even if they reach the same position.
- **The opponent plays one strategy-selected move per turn** (§4), and its draws branch exhaustively.
- **Winning means strictly more points.** A tie counts as a loss. Going-out bonuses (twice the opponent's remaining rack) and the six-scoreless-turns ending are applied by the rules engine.
- **Results are reproducible.** A completed run writes byte-identical output files at any `-workers` count. With `-stop-after-wins` and several workers, exactly which partial figures appear depends on timing, but the verdict "at least N winning paths exist" is always correct.

The search splits at the player's first move: each first move is a separate task, and workers take tasks as they free up. Results are always written in the same fixed order of first moves, whatever order the work finishes in.

---

## 6. Outputs

Every run writes to `cmd/exhaustive/results/<outdir>/`:

| File | Contents |
|---|---|
| `summary.txt` | Totals (nodes, game paths, wins, losses, draws, runtime, speed, depth) and the **win path analysis**: winning first moves, whether exactly one first move wins, whether winning lines ever split, whether the winning path is unique, and sample split points. Also overall win rate, game lengths, winning margins, first moves that always win, and the best first moves by win rate. Echoed to the console at the end. |
| `root_summary.txt` | Wins and losses for **every** possible first move, in a fixed order. |
| `winning_paths.txt` | Every winning line as a numbered move-by-move history (`P:` player, `O:` opponent, drawn tiles noted), with final scores. |
| `decision_stats.txt` | Every player decision point with at least one winning continuation: the moves that led there, and wins and losses for each choice available. Not written with `-no-decision-stats`. |
| `divergences.txt` | Every player decision point with two or more winning continuations: exactly where winning lines split. |
| `paths_visualized.html` | The interactive explorer, when built (§9). |
| `checkpoint.json` | Present only while a run is incomplete. |

**Listing caps and exact counting.** A position can have millions of winning lines, and listing them all writes gigabytes. The three `-max-*` caps limit only how many items are *written out in full*. Every count, verdict and the root summary stay exact regardless, and a file whose cap was reached ends with a one-line note saying how many more were found but not listed.

**Move notation.** `8D RETA.N +68` is a play starting at row 8, column D. A number first means the word runs across; a letter first (`D8`) means it runs down. The letters are the tiles placed, `.` marks a tile already on the board that the word plays through, a lowercase letter is a blank, and `+68` is the score. `EXCH ABC +0` is an exchange, `PASS +0` a pass, and `(drew QI)` the tiles drawn on that branch.

---

## 7. Checkpoints and resuming

The program checkpoints as each first move completes: the checkpoint records which first moves are fully searched, every exact total, and how far each output file has been written. On `-resume` it checks that the position and settings match, trims the output files back to the recorded point, and carries on with the remaining first moves. Work on first moves that were in progress when the run stopped is redone.

Reports are written whenever a run ends — completed, stopped by `-stop-after-wins`, or interrupted with Ctrl-C — and incomplete runs are clearly marked, with their figures labeled as lower bounds. The checkpoint is deleted when a run completes and kept otherwise. A checkpoint from a different position, word list, distribution or opponent strategy is refused.

### 7.1 Stopping and resuming in slices

`-stop-after-wins` counts **every** winning path the run knows about, including those restored from a checkpoint. Giving the same plain number to slice after slice would make each slice smaller than the last. Write it as `+N` to mean *N more in this run*: on a resume, `-stop-after-wins=+1000000` stops once a million more have been found. On a fresh run, `+N` and `N` are the same. If a plain threshold is given on a resume and the checkpoint already meets it, the program says so and raises it for that run rather than stopping having done nothing.

`Total winning paths:` in a stopped run's `summary.txt` includes first moves that were still in progress when the stop came, whose lines were discarded rather than listed. It is an exact count of paths proven to exist and an upper bound on how many appear in `winning_paths.txt`.

### 7.2 Emptying the listing between slices

A resume normally refuses to continue if an output file is shorter than the checkpoint recorded, since that usually means it was damaged. `-allow-drained-listing` allows it for `winning_paths.txt` only: a listing that was shortened or deleted since the checkpoint is accepted as it is, noted on the console, and appended to. A very large search can then run in slices — stop with `-stop-after-wins=+N`, process and empty `winning_paths.txt`, resume with `-resume -allow-drained-listing` — and the slices joined end to end are exactly the listing one uninterrupted run would write.

---

## 8. Performance

The size of the search is fixed by the position, so runtime grows with the game tree, and draw branching grows it fast. To answer "does any win exist?" quickly, use `-stop-after-wins 1`; save full runs for complete enumeration.

- **Workers.** The search uses every core by default. Pass `-workers` with a lower number to keep the machine responsive.
- **Memory.** Memory stays modest and flat, mostly the shared word list. If you have memory to spare, `-gogc 1000 -mem-limit-mb 6000` trades a larger heap for less garbage-collection time.
- **Opponent reply cache.** With an empty bag, the opponent's reply depends only on the board and its rack, so replies already worked out are reused. Each worker gets `-oppcache-mb` megabytes (default 32), so the total is that times the number of workers. Only exact matches are reused, so results are identical with the cache on or off; the hit rate is printed at the end.
- **Keep the machine awake.** A sleeping or locked machine throttles long runs. Ctrl-C and `-resume` let you split a long run across sessions.

---

## 9. The interactive explorer

After a run, the winning lines can be opened as an interactive page. A full board with premium squares, both racks and the score sits beside a set of small board cards, one for each winning move available at that point: your move in teal, the opponent's reply in amber. Choose a card to play it onto the board and see the winning moves for the next turn, down to the final margin; the line so far stays above the cards, and choosing any earlier step returns to it. Blanks are shown as lowercase blue letters. The page is a single self-contained file, `paths_visualized.html`, in the run's results folder. It needs only a web browser and makes no network connections, so it also works offline and can be copied anywhere.

### 9.1 Being offered it

After a run that completes or stops at `-stop-after-wins`, if the console is interactive and at least one winning path was listed, the program asks:

```
[ exhaustive ] winning_paths.txt lists 191 winning paths (14.2 KB)
[ exhaustive ] positions with very large winning path counts can take a long time to load and may exhaust memory in the browser
[ exhaustive ] generate the interactive path visualization? (y/n):
```

Answer `y` to build the page and open it in your browser, or `n` to skip it. The search results are already written either way. The question is never asked after Ctrl-C, when no winning path was listed, or when the program's input isn't a terminal, so a scripted run never waits for an answer.

The program also notes, before asking, when the explorer will show only part of the search: when the run stopped at `-stop-after-wins`, when `-allow-drained-listing` was used, or when `-max-winning-paths` capped the listing. Raise or remove the cap (`-max-winning-paths 0`) to include every line.

### 9.2 Always or never

`-visualize` builds and opens the page without asking. `-no-visualize` never offers it. Building the page never affects the search results, and a failure never changes the program's exit status: if the page can't be built, the reason is printed and the search reports stand; if it is built but no browser opens, its location is printed so you can open it yourself.

---

## 10. Building from source

The included `exhaustive.exe` is the program built from the source in the package: this command's source beside this README, and Macondo's throughout the rest of the package folder. If it can't run on your machine (§11), you can build your own copy. You need **Go 1.26.1 or newer** from https://go.dev/dl/. Any Go from 1.21 onward also works: it downloads the exact version required automatically on the first build.

From the package folder:

```powershell
go build -o exhaustive.exe ./cmd/exhaustive     # Windows
go build -o exhaustive ./cmd/exhaustive         # Linux or macOS
```

The first build downloads the dependencies Macondo needs, which takes a few minutes; later builds are quick. The new program replaces the included one and is used exactly the same way (on Linux and macOS, run it as `./exhaustive`).

---

## 11. Troubleshooting

### 11.1 Windows won't run the program

The program isn't signed by a publisher Windows recognizes, and the folder came from a download, so Windows may get in the way the first time.

| What you see | What to do |
|---|---|
| "Windows protected your PC" | Choose **More info**, then **Run anyway**. Or, before extracting, right-click the downloaded `.zip`, choose **Properties**, tick **Unblock**, click OK, and extract it again; nothing extracted from an unblocked zip carries the warning. From PowerShell: `Unblock-File .\downloaded.zip`, or after extracting, `Get-ChildItem -Recurse \| Unblock-File` in the package folder. |
| The program vanishes, or Windows Security reports a threat | Some antivirus tools flag unsigned programs built with Go. Open **Windows Security → Virus & threat protection → Protection history**, find the entry for `exhaustive.exe`, and choose **Allow on device** or **Restore**. If you'd rather not, build your own copy (§10). |
| "Smart App Control blocked an app that may be unsafe" | Smart App Control has no per-program exception. Build your own copy (§10), or run the program on another machine. |
| A window flashes and closes | The program was double-clicked. Run it from a terminal (§2). |
| `exhaustive.exe is not recognized` | The terminal isn't in the package folder, or PowerShell needs `.\` in front: `.\exhaustive.exe`. |
| `cannot locate the macondo data directory` | The terminal isn't in the package folder (a common slip is opening it in `cmd\exhaustive\` instead), or the zip wasn't fully extracted. Extract everything, open the terminal in the folder containing `data\`, and run again. Running from inside the zip in File Explorer doesn't work. |
| Paths containing spaces fail | Quote them: `-pos "my puzzle.spos"`. |
| Position files don't show in Notepad's Open dialog | Notepad lists only `.txt` files at first. Choose **All files** in the dialog, or open the file in the position builder (§3.4). |

### 11.2 Errors from the program

| Message | Fix |
|---|---|
| `opening position file: ... no such file` (or `cannot find the file`) | The file isn't in `cmd/exhaustive/positions/` or where you said. Pass the bare name for files in that folder, or a full path. |
| `line N: invalid board character` | Board rows may contain only `.`, `A`–`Z` and `a`–`z` (blanks). |
| `line N: invalid rack character` | Racks may contain only `A`–`Z` and `?`. |
| `missing Turn section` (or another section) | Every section except `Bag:` is required (§3). |
| `constructing game from position ... cannot remove the tiles ... from the bag` | The position uses more of some letter than the standard set has (§3.1). A line of raw log text from the rules engine may print just before it. |
| `bag mismatch: the Bag section lists N tile(s) but ...` | With the standard set enforced, `Bag:` must list exactly the tiles not on the board or the racks (§3.1). |
| `creating game rules ...: open .../data/lexica/gaddag/<name>.kwg` | No word list of that `-lexicon` name in `data/lexica/gaddag/`. NWL23 is the only word list included. |
| `reading base letter distribution` error | No file of that `-letterdist` name in `data/letterdistributions/` (those files have no extension). |
| `building macondo equity calculator` error | No strategy data for that lexicon in `data/strategy/`. `-opponent-strategy highscore` needs none. |
| `unexpected arguments after flags` | A switch was given a value (§2.1). Remove the value. |
| `invalid -stop-after-wins` | Give a count (`1000`) or the relative form (`+1000`). |
| `cannot resume: ... is smaller ... than the checkpoint recorded` | An output file was shortened since the checkpoint. If you did that deliberately, add `-allow-drained-listing` (§7.2); otherwise delete `checkpoint.json` and run again. |
| `checkpoint position hash mismatch` | The position file, word list, distribution or opponent strategy changed since the checkpoint. Delete `checkpoint.json` and run again. |
| `-visualize and -no-visualize cannot both be given` | Use one or neither. |
| `position file ... not found` after `-build` | The file isn't in `cmd/exhaustive/positions/` or where you said. Run `-build` on its own to start from an empty board. |
| `-build takes the file to open directly` | Give the file after `-build` (`-build puzzle.spos`), not with `-pos`. |
| `-build takes at most one position file` | Name one file, and put any other flag, such as `-no-color`, before `-build`. |

### 11.3 Other behavior

| What you see | Why |
|---|---|
| Garbled characters like `←[38;5;208m` | The terminal doesn't support colors. Use PowerShell or Windows Terminal, or pass `-no-color`. |
| Progress stays still for a long time, with `now` at `0` | One very large first move is being searched while the rest wait for it. This is normal (§2.3). |
| Ctrl-C ends the program with no checkpoint message | Some terminals, including Git Bash's default window, end the program outright. Resume from the last periodic checkpoint with `-resume`, or use PowerShell or Windows Terminal. |
| No explorer prompt after a run | It appears only on an interactive terminal, after at least one winning path was listed, and never after Ctrl-C (§9.1). Use `-visualize` to build it regardless. |
| The explorer page is slow to open or closes the browser tab | The run listed too many lines for the browser to hold. Cap the listing with `-max-winning-paths` and run again. |
| The machine feels sluggish during a run | The search uses every core. Pass `-workers` with a smaller number. |
| The builder says exhaustive is no longer running | The program was stopped, so the page can't save. Choose **Copy** to keep the file text, then run `-build` again. |
| The builder page opens in a browser you don't use | It opens in the system's default browser. Copy the address printed in the console into the browser you prefer. |
