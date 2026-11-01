package httpui

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"strings"
)

// cookieName holds the session token once the browser has presented it once in
// the URL. Keeping it in a cookie rather than the query string means the token
// stops appearing in the address bar, in window.history, and in any Referer the
// page might send.
const cookieName = "smbsync_token"

// tokenParam is the one-time query parameter on the URL printed at startup.
const tokenParam = "t"

// newToken returns a 256-bit URL-safe token.
//
// The server listens on loopback, but loopback is not a security boundary: any
// process on the machine, and any web page the user has open, can send requests
// to 127.0.0.1. The token is what makes this API the user's and not every
// JavaScript context's.
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// authorized reports whether a request carries the session token.
//
// Comparison is constant-time: a byte-at-a-time compare against a token an
// attacker can guess interactively is exactly the case timing attacks are for.
func (s *Server) authorized(r *http.Request) bool {
	if c, err := r.Cookie(cookieName); err == nil && s.tokenEquals(c.Value) {
		return true
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		if s.tokenEquals(strings.TrimPrefix(h, "Bearer ")) {
			return true
		}
	}
	return false
}

func (s *Server) tokenEquals(got string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
}

// checkOrigin defends against two separate attacks that both come from the
// browser rather than from the network.
//
// DNS rebinding: an attacker's domain resolves to 127.0.0.1, so the browser
// treats their page as same-origin with us and sends our cookie. The Host
// header still carries their domain, so requiring a loopback Host defeats it.
//
// Cross-site requests: a page on another origin can issue requests to us, and
// although it cannot read same-site-strict cookie responses, refusing outright
// is cheaper to reason about than relying on that. Browsers set Origin on
// anything that is not a simple same-origin GET.
func (s *Server) checkOrigin(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if !isLoopbackName(host) {
		return false
	}

	origin := r.Header.Get("Origin")
	if origin == "" {
		// No Origin: a same-origin navigation or a non-browser client such as
		// curl. The token is still required, so this is not a hole.
		return true
	}
	return s.origins[origin]
}

func isLoopbackName(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// guard wraps a handler with the origin and token checks.
func (s *Server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.checkOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if !s.authorized(r) {
			writeErr(w, http.StatusUnauthorized, "unauthorized",
				"this page needs the link syncctl printed at startup")
			return
		}
		h(w, r)
	}
}

// securityHeaders applies to every response, including the HTML page.
//
// The CSP matters more than usual here: the page talks to a local API that can
// read the filesystem, so a single injected script would be a serious problem.
// Nothing is loaded from a CDN and nothing is inlined, so the policy can be
// strict enough to make injection useless.
func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr := w.Header()
		hdr.Set("X-Content-Type-Options", "nosniff")
		hdr.Set("X-Frame-Options", "DENY")
		hdr.Set("Referrer-Policy", "no-referrer")
		hdr.Set("Cross-Origin-Resource-Policy", "same-origin")
		hdr.Set("Cross-Origin-Opener-Policy", "same-origin")
		hdr.Set("Content-Security-Policy",
			"default-src 'none'; script-src 'self'; style-src 'self'; "+
				"img-src 'self' data:; connect-src 'self'; font-src 'self'; "+
				"base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.ServeHTTP(w, r)
	})
}
