package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed builder.html
var builderPage string

const positionExt = ".spos"

type builderConfig struct {
	Text  string   `json:"text"`
	Name  string   `json:"name"`
	Files []string `json:"files"`
	Dir   string   `json:"dir"`
	Ext   string   `json:"ext"`
	Page  int      `json:"page"`
}

type builderSave struct {
	Name      string `json:"name"`
	Text      string `json:"text"`
	Overwrite bool   `json:"overwrite"`
}

type builderServer struct {
	dir    string
	start  builderConfig
	hosts  map[string]bool
	mu     sync.Mutex
	pages  map[int]bool
	next   int
	gone   *time.Timer
	closed chan struct{}
	once   sync.Once
}

// runBuilder serves the position builder on a local address until the page closes it or the user presses Ctrl-C
func runBuilder(base, file string) int {
	b := &builderServer{dir: filepath.Join(base, "positions"), pages: map[int]bool{}, closed: make(chan struct{})}
	b.start = builderConfig{Name: "my-position", Dir: b.dir + string(os.PathSeparator), Ext: positionExt}
	if file != "" {
		path := resolvePositionPath(base, file)
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "%s position file %s not found (bare names are looked for as given, then in %s)\n", logPrefix(codeRed), file, b.dir)
			} else {
				fmt.Fprintf(os.Stderr, "%s opening position file: %v\n", logPrefix(codeRed), err)
			}
			return 1
		}
		text, err := decodePositionText(data)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s reading position file %s: %v\n", logPrefix(codeRed), path, err)
			return 1
		}
		name := filepath.Base(path)
		b.start.Text = text
		b.start.Name = strings.TrimSuffix(name, filepath.Ext(name))
		fmt.Fprintf(os.Stderr, "%s opening %s in the position builder\n", logPrefix(codeCyan), path)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s cannot start the position builder: %v\n", logPrefix(codeRed), err)
		return 1
	}
	port := ln.Addr().(*net.TCPAddr).Port
	b.hosts = map[string]bool{fmt.Sprintf("127.0.0.1:%d", port): true, fmt.Sprintf("localhost:%d", port): true}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		fmt.Fprintf(os.Stderr, "%s cannot start the position builder: %v\n", logPrefix(codeRed), err)
		return 1
	}
	token := hex.EncodeToString(raw)
	url := fmt.Sprintf("http://127.0.0.1:%d/%s/", port, token)
	mux := http.NewServeMux()
	mux.HandleFunc("/"+token+"/", b.handle(token))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	fmt.Fprintf(os.Stderr, "%s position builder running at %s\n", logPrefix(codeCyan), url)
	if err := openTarget(url); err != nil {
		fmt.Fprintf(os.Stderr, "%s could not open a browser (%v); open the address above by hand\n", logPrefix(codeYellow), err)
	}
	fmt.Fprintf(os.Stderr, "%s saves go to %s as %s files; choose Close builder in the page, or press Ctrl-C here, to finish\n", logPrefix(codeOrange), b.dir, positionExt)
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case <-b.closed:
		fmt.Fprintf(os.Stderr, "%s position builder closed\n", logPrefix(codeGreen))
	case <-sigCh:
		fmt.Fprintf(os.Stderr, "%s position builder stopped; anything not saved from the page is lost\n", logPrefix(codeYellow))
	}
	signal.Stop(sigCh)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
	return 0
}

// finish ends the builder exactly once
func (b *builderServer) finish() {
	b.once.Do(func() { close(b.closed) })
}

// handle routes the builder page and its requests, all of which live under the session token
func (b *builderServer) handle(token string) http.HandlerFunc {
	prefix := "/" + token + "/"
	return func(w http.ResponseWriter, r *http.Request) {
		if !b.hosts[r.Host] {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		switch route := strings.TrimPrefix(r.URL.Path, prefix); {
		case route == "" && r.Method == http.MethodGet:
			b.page(w)
		case route == "list" && r.Method == http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"files": b.list()})
		case route == "open" && r.Method == http.MethodGet:
			b.open(w, r.URL.Query().Get("name"))
		case route == "save" && r.Method == http.MethodPost:
			b.save(w, r)
		case route == "close" && r.Method == http.MethodPost:
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			b.finish()
		case route == "gone" && r.Method == http.MethodPost:
			b.left(r.URL.Query().Get("page"))
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}
}

// left forgets a page that was closed and ends the builder shortly after the last one goes, unless another loads first
func (b *builderServer) left(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.pages {
		if strconv.Itoa(k) == id {
			delete(b.pages, k)
		}
	}
	if len(b.pages) == 0 && b.gone == nil {
		b.gone = time.AfterFunc(5*time.Second, b.finish)
	}
}

// page serves the builder with its starting position and the current list of saved positions
func (b *builderServer) page(w http.ResponseWriter) {
	b.mu.Lock()
	if b.gone != nil {
		b.gone.Stop()
		b.gone = nil
	}
	b.next++
	b.pages[b.next] = true
	cfg := b.start
	cfg.Page = b.next
	b.mu.Unlock()
	cfg.Files = b.list()
	data, err := json.Marshal(cfg)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
	fmt.Fprint(w, strings.Replace(builderPage, "{\"builder\":0}", string(data), 1))
}

// list names the position files in the positions folder that the builder can open
func (b *builderServer) list() []string {
	entries, err := os.ReadDir(b.dir)
	if err != nil {
		return []string{}
	}
	names := []string{}
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if e.Type().IsRegular() && (ext == positionExt || ext == ".txt") {
			names = append(names, e.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
	return names
}

// open returns the text of one listed position file
func (b *builderServer) open(w http.ResponseWriter, name string) {
	found := false
	for _, n := range b.list() {
		if n == name {
			found = true
		}
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": name + " is no longer in " + b.dir})
		return
	}
	data, err := os.ReadFile(filepath.Join(b.dir, name))
	if err == nil {
		var text string
		if text, err = decodePositionText(data); err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"text": text})
			return
		}
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not read " + name + ": " + err.Error()})
}

// save writes the page's position file into the positions folder, refusing to replace a file unless asked
func (b *builderServer) save(w http.ResponseWriter, r *http.Request) {
	var req builderSave
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "the save request could not be read"})
		return
	}
	name, err := cleanPositionName(req.Name)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	file := name + positionExt
	path := filepath.Join(b.dir, file)
	if _, err := os.Stat(path); err == nil && !req.Overwrite {
		writeJSON(w, http.StatusConflict, map[string]any{"path": path})
		return
	}
	text := strings.ReplaceAll(req.Text, "\r\n", "\n")
	if runtime.GOOS == "windows" {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if err := writeFileAtomic(b.dir, path, []byte(text)); err != nil {
		fmt.Fprintf(os.Stderr, "%s could not save %s: %v\n", logPrefix(codeRed), path, err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not save " + path + ": " + err.Error()})
		return
	}
	fmt.Fprintf(os.Stderr, "%s saved %s; search it with -pos %s\n", logPrefix(codeGreen), path, file)
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "name": file, "files": b.list()})
}

// cleanPositionName turns a name typed in the builder into a safe file name without its extension
func cleanPositionName(name string) (string, error) {
	n := strings.TrimSpace(name)
	for _, ext := range []string{positionExt, ".txt"} {
		if strings.HasSuffix(strings.ToLower(n), ext) {
			n = strings.TrimSpace(n[:len(n)-len(ext)])
		}
	}
	if n == "" {
		return "", fmt.Errorf("give the position a name first")
	}
	if len(n) > 100 {
		return "", fmt.Errorf("the name is too long; keep it under 100 characters")
	}
	for _, c := range n {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(" _.-", c)) {
			return "", fmt.Errorf("names may use only letters, digits, spaces, dots, dashes and underscores")
		}
	}
	if strings.HasPrefix(n, ".") || strings.HasSuffix(n, ".") {
		return "", fmt.Errorf("names cannot start or end with a dot")
	}
	stem := strings.ToUpper(strings.SplitN(n, ".", 2)[0])
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return "", fmt.Errorf("%s is a name Windows reserves; choose another", n)
	}
	return n, nil
}

// writeFileAtomic replaces a file by writing a temporary file beside it and renaming it into place
func writeFileAtomic(dir, path string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".builder-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// writeJSON sends a JSON response with the given status
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}