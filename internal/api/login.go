package api

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"dropday/internal/auth"
)

const loginsPerMinute = 30

// loginLimiter allows a fixed number of logins per address in each minute.
type loginLimiter struct {
	mu     sync.Mutex
	window time.Time
	counts map[string]int
}

func newLoginLimiter() *loginLimiter { return &loginLimiter{counts: map[string]int{}} }

func (l *loginLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.window) >= time.Minute {
		l.window = now
		clear(l.counts)
	}
	l.counts[ip]++
	return l.counts[ip] <= loginsPerMinute
}

// clientIP prefers the address HAProxy adds at the end of the header. Earlier entries come from the
// client and could be made up.
func clientIP(r *http.Request) string {
	if chain := r.Header.Get("X-Forwarded-For"); chain != "" {
		parts := strings.Split(chain, ",")
		return strings.TrimSpace(parts[len(parts)-1])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// devLogin hands a token to anyone who asks. This is a demo: there are no passwords.
func (s *Server) devLogin(w http.ResponseWriter, r *http.Request) error {
	if !s.logins.allow(clientIP(r), time.Now()) {
		return fail(http.StatusTooManyRequests, "too_many_logins")
	}
	raw, err := readBody(r)
	if err != nil {
		return err
	}
	var in struct {
		UserID string `json:"user_id"`
	}
	if json.Unmarshal(raw, &in) != nil || !auth.ValidUserID(in.UserID) {
		return fail(http.StatusBadRequest, "invalid_user_id")
	}
	writeJSON(w, http.StatusOK, map[string]string{"token": auth.Mint(s.cfg.AuthKey, in.UserID)})
	return nil
}
