package web

import "net/http"

// Protect отклоняет межсайтовые изменения и ограничивает размер тела HTTP-запроса.
func Protect(next http.Handler) http.Handler {
	protected := http.NewCrossOriginProtection().Handler(http.MaxBytesHandler(next, 1<<20))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-store")
		protected.ServeHTTP(w, r)
	})
}
