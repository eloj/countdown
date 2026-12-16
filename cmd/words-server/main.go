package main

/*
	Serves requests at /countdown/v1/words/<string>
*/

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	cntw "github.com/eloj/countdown/pkg/words"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type serverState struct {
	cw *cntw.Countdown
}

type errorResponse struct {
	Error       string `json:"error"`
	Description string `json:"description,omitempty"`
}

type wordsResponse struct {
	Query      string   `json:"query"`
	Duration   float64  `json:"duration_ms"`
	NumHits    int      `json:"num_hits"`
	NumChecked int      `json:"num_checked"`
	MinDist    int      `json:"min_dist,omitempty"` // Only valid if words > 0
	MaxDist    int      `json:"max_dist,omitempty"` // ibid.
	Words      []string `json:"words"`
}

var (
	conf  Config
	state serverState
)

func sendResponse(w http.ResponseWriter, status int, payload interface{}) error {
	b, err := json.Marshal(payload)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return err
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err = w.Write(b)
	return err
}

func sendErrorResponse(w http.ResponseWriter, status int, msg string, desc string) error {
	res := errorResponse{Error: msg, Description: desc}
	return sendResponse(w, status, res)

}

func (state *serverState) wordsHandler(w http.ResponseWriter, r *http.Request) {
	// Setup defaults
	args := &wordParams{
		Limit:   conf.DefaultLimit,
		Maxdist: conf.DefaultMaxDist,
	}

	if !strings.HasPrefix(r.URL.Path, "/countdown/v1/words/") {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	switch r.Method {
	case "GET":
		if err := parseWordParams(r.URL, args); err != nil {
			log.Error().Err(err).Msg("Query parameter error")
			sendErrorResponse(w, http.StatusBadRequest, "Query parameter error", err.Error())
			return
		}
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	scramble := strings.TrimPrefix(r.URL.Path, "/countdown/v1/words/")

	start := time.Now()
	result := state.cw.FindWords(scramble, args.Limit, args.Maxdist)
	elapsed_ns := time.Since(start)

	// Sort and extract just the words for the response
	sorted := result.Sort()

	sortedWords := make([]string, len(sorted))
	for i, worddist := range sorted {
		sortedWords[i] = worddist.Word
	}

	// Convert nanosecond duration into milliseconds.
	durationMs := float64(elapsed_ns) / float64(time.Millisecond)

	res := wordsResponse{
		Query:      result.Query,
		Duration:   durationMs,
		NumHits:    result.NumHits,
		NumChecked: result.NumChecked,
		MinDist:    0,
		MaxDist:    0,
		Words:      sortedWords,
	}

	// Extract actual min and max distance of result
	if len(sortedWords) > 0 {
		res.MinDist = sorted[0].Dist
		res.MaxDist = sorted[len(sortedWords)-1].Dist
	}

	log.Debug().Interface("args", args).Str("q", scramble).Int("hits", res.NumHits).Int("checked", res.NumChecked).Dur("find_ms", elapsed_ns).Msg("Query")

	sendResponse(w, 200, res)
}

func startHTTPServer(stop context.CancelFunc) *http.Server {
	srv := &http.Server{
		Addr: fmt.Sprintf(":%d", conf.Port),
	}

	http.HandleFunc("/countdown/v1/words/", state.wordsHandler)

	go func() {
		if err := srv.ListenAndServe(); err != http.ErrServerClosed {
			log.Error().Err(err).Msg("Server stopping due to listen error")
			stop()
		}
	}()

	return srv
}

func main() {
	conffile := flag.String("config", "config/words-server.yaml", "Configuration file")

	zerolog.DurationFieldUnit = time.Millisecond // The default, but let's be explicit.

	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: %s [options]\n", os.Args[0])
		flag.PrintDefaults()
	}

	flag.Parse()

	if err := conf.readConfigurationFile(*conffile); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to read configuration from '%s': %v\n", *conffile, err)
		os.Exit(1)
	}

	// Use the colorful writer if stderr is the console.
	se, _ := os.Stderr.Stat()
	if (se.Mode() & os.ModeCharDevice == os.ModeCharDevice) {
		log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.RFC3339})
	}
	log.Info().Interface("configuration", conf).Msg("")

	state.cw = cntw.NewCountdown(conf.MinWordLen, conf.MaxWordLen)

	for idx, dict := range conf.Dictionaries {
		rejectDupes := conf.DupeCheck == "always" || idx > 0 && conf.DupeCheck == "auto"
		num, dupes, err := state.cw.AddDictionaryFile(dict, rejectDupes)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading dictionary '%s', skipped.\n", dict)
		} else {
			log.Info().Int("words", num).Int("dupes", dupes).Str("source", dict).Msg("Loaded dictionary.")
		}
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := startHTTPServer(stop)

	log.Info().Msg("Server started. Waiting for signal.")

	<-sigCtx.Done()

	log.Info().Msg("Shutdown signal received.")

	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(bgCtx); err != nil {
		log.Error().Err(err).Msg("Graceful shutdown failed")
	}

	log.Info().Msg("Server exiting.")
}
