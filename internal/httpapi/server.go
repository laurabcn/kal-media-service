// Package httpapi exposes the media service over HTTP to the Python backend.
package httpapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"kal/internal/media"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

type Server struct {
	Media  *media.Service
	APIKey string
	Log    *slog.Logger
}

func (s *Server) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID, middleware.Recoverer, middleware.Timeout(30*time.Second), s.logRequests)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	r.Group(func(r chi.Router) {
		r.Use(s.requireAPIKey)
		r.Post("/media", s.register)
		r.Get("/media/{id}", s.get)
		r.Post("/media/{id}/process", s.process)
		r.Delete("/media/{id}", s.delete)
	})
	return r
}

type mediaResponse struct {
	ID          string       `json:"id"`
	Kind        media.Kind   `json:"kind"`
	ContentType string       `json:"content_type"`
	Status      media.Status `json:"status"`
	Error       string       `json:"error,omitempty"`
	UploadURL   string       `json:"upload_url,omitempty"`
	// Thumbnails maps a variant name ("small", "large") to a time-limited URL.
	// Present only once the media is ready. For a video they show its poster frame.
	Thumbnails map[string]string `json:"thumbnails,omitempty"`
	// Video is the web rendition of a ready video.
	Video string `json:"video,omitempty"`
}

// respond writes m as JSON, adding thumbnail URLs when there are any.
func (s *Server) respond(w http.ResponseWriter, r *http.Request, status int, m media.Media, uploadURL string) {
	thumbs, err := s.Media.ThumbnailURLs(r.Context(), m)
	if err != nil {
		s.fail(w, err)
		return
	}
	video, err := s.Media.VideoURL(r.Context(), m)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, status, mediaResponse{
		ID: m.ID, Kind: m.Kind, ContentType: m.ContentType,
		Status: m.Status, Error: m.LastError, UploadURL: uploadURL, Thumbnails: thumbs, Video: video,
	})
}

// POST /media {"id": "<uuid>", "content_type": "image/jpeg"}
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID          string `json:"id"`
		ContentType string `json:"content_type"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	m, url, err := s.Media.Register(r.Context(), in.ID, in.ContentType)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.respond(w, r, http.StatusOK, m, url)
}

// GET /media/{id}
func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	m, err := s.Media.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.respond(w, r, http.StatusOK, m, "")
}

// POST /media/{id}/process: call after the upload, or again later to retry.
func (s *Server) process(w http.ResponseWriter, r *http.Request) {
	m, err := s.Media.RequestProcessing(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.respond(w, r, http.StatusAccepted, m, "")
}

// DELETE /media/{id}: removes the media and all its files. Idempotent.
func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	if err := s.Media.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, media.ErrDeleting):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, media.ErrInvalidID):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, media.ErrUnsupportedType):
		writeError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, media.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, media.ErrNotUploaded):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.Log.Error("request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func (s *Server) requireAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.APIKey)) != 1 {
			writeError(w, http.StatusUnauthorized, "invalid API key")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		s.Log.Info("request",
			"method", r.Method, "path", r.URL.Path, "status", ww.Status(),
			"duration", time.Since(start), "request_id", middleware.GetReqID(r.Context()))
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
