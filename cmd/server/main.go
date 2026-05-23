package main

import (
	"context"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/joebrosnihan/mobile-agents/internal/api"
	"github.com/joebrosnihan/mobile-agents/internal/runner"
	"github.com/joebrosnihan/mobile-agents/internal/store"
	"github.com/joebrosnihan/mobile-agents/web"
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	dbPath := flag.String("db", "", "sqlite path (default ~/.mobile-agents/data.db)")
	claudePath := flag.String("claude", "", "path to claude binary (default: lookup in PATH)")
	flag.Parse()

	if *dbPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			log.Fatalf("home dir: %v", err)
		}
		dir := filepath.Join(home, ".mobile-agents")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatalf("mkdir: %v", err)
		}
		*dbPath = filepath.Join(dir, "data.db")
	}

	if *claudePath == "" {
		p, err := exec.LookPath("claude")
		if err != nil {
			log.Fatalf("claude not found in PATH; pass --claude")
		}
		*claudePath = p
	}

	db, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()

	if err := db.MarkInflightActionsCrashed(context.Background()); err != nil {
		log.Printf("crash recovery: %v", err)
	}

	rn := runner.New(db, *claudePath)
	server := api.NewServer(db, rn)

	mux := http.NewServeMux()
	server.Routes(mux)

	// Static frontend.
	sub, err := fs.Sub(web.FS, "dist")
	if err != nil {
		log.Fatalf("static fs: %v", err)
	}
	static := http.FileServer(http.FS(sub))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// SPA fallback: if path has no extension and isn't a real file, serve index.html.
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			r.URL.Path = "/"
			static.ServeHTTP(w, r)
			return
		}
		if _, err := fs.Stat(sub, p); err == nil {
			static.ServeHTTP(w, r)
			return
		}
		if !strings.Contains(filepath.Base(p), ".") {
			r.URL.Path = "/"
			static.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})

	handler := api.GzipMiddleware(mux)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("listening on %s", *addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	log.Printf("shutting down")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
