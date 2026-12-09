package middleware

import (
	"net/http"

	chimiddleware "github.com/go-chi/chi/v5/middleware"
)

// LogWithoutQuery omits credentials carried in legacy SSE and checkout URLs.
func LogWithoutQuery(next http.Handler) http.Handler {
	logged := chimiddleware.Logger(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sanitized := r.WithContext(r.Context())
		sanitized.RequestURI = r.URL.EscapedPath()
		logged.ServeHTTP(w, sanitized)
	})
}
