package stream

import (
	"errors"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
)

// AdminHandler serves GET /status, the StreamStatus as JSON, and POST /promote,
// which promotes a replica (Promote) and answers the status, or 409 with
// {"error": "..."} for a node that is not a replica, relative to the prefix the
// application mounts it under, as Node.AdminHandler is. It has no
// authentication.
func (s *StreamNode) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		nodeutil.WriteJSON(w, http.StatusOK, s.Status())
	})
	mux.HandleFunc("POST /promote", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Promote(r.Context()); err != nil {
			if errors.Is(err, ErrNotReplica) {
				nodeutil.WriteJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
				return
			}
			w.Header().Del("Content-Disposition")
			code := http.StatusInternalServerError
			if errors.Is(err, nodeutil.ErrNotReady) || errors.Is(err, nodeutil.ErrClosed) {
				code = http.StatusServiceUnavailable
			}
			nodeutil.WriteJSON(w, code, map[string]string{"error": err.Error()})
			return
		}
		nodeutil.WriteJSON(w, http.StatusOK, s.Status())
	})
	return mux
}

// HealthHandler serves /healthz (the node is open), /readyz (200 or 503 with
// the reason) and, when the metrics registerer is also a gatherer, /metrics.
func (s *StreamNode) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if s.ctx.Err() != nil {
			http.Error(w, "closed", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Ready(); err != nil {
			http.Error(w, nodeutil.ReadinessReason(err), http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ready\n"))
	})
	if g, ok := s.reg.(prometheus.Gatherer); ok {
		mux.Handle("/metrics", promhttp.HandlerFor(g, promhttp.HandlerOpts{}))
	}
	return mux
}
