package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ziyuanhe/edge-tts-api/internal/config"
	"github.com/ziyuanhe/edge-tts-api/internal/edge"
	"github.com/ziyuanhe/edge-tts-api/internal/httpapi"
)

func main() {
	configPath := flag.String("config", valueFromEnv("CONFIG_PATH", "/data/config.yaml"), "path to the persistent YAML configuration file")
	address := flag.String("listen", valueFromEnv("LISTEN_ADDR", ":8080"), "HTTP listen address")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	store, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("load configuration: %v", err)
	}
	server := httpapi.DefaultHTTPServer(*address, httpapi.New(store, edge.NewClient()))

	go func() {
		log.Printf("Edge TTS service listening on %s; configuration: %s", *address, *configPath)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP server: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	shutdownContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownContext); err != nil {
		log.Printf("graceful shutdown: %v", err)
	}
}

func valueFromEnv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
