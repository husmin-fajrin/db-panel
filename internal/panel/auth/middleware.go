package auth

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// CookieName is the name of the session cookie the panel set while it
// served plain HTTP. It is no longer read; logout still expires it.
const CookieName = "dbpanel_session"

// SecureCookieName is the name of the session cookie. Browsers only accept
// a "__Host-" cookie that is Secure, has Path=/ and no Domain, which pins it
// to this exact origin.
const SecureCookieName = "__Host-" + CookieName

// SessionToken returns the session token the request carries in the
// "__Host-" cookie.
func SessionToken(r *http.Request) (string, bool) {
	if c, err := r.Cookie(SecureCookieName); err == nil && c.Value != "" {
		return c.Value, true
	}
	return "", false
}

type ctxKey struct{}

// tokenCtxKey holds the session token RequireLogin accepted.
type tokenCtxKey struct{}

// retryDelay holds back RetryReplaced, so that a browser whose new cookie is
// still on its way does not use up its redirect limit before it arrives.
const retryDelay = 200 * time.Millisecond

// RetryReplaced answers a request whose session token was replaced a moment
// ago (Sessions.Replaced): 307 to the same URL, so the browser sends the
// same method and body again with the cookie it holds by then. Nothing is
// done for the replaced token; a copy of it only ever gets this answer, and
// the login page once it is no longer recognised.
func RetryReplaced(w http.ResponseWriter, r *http.Request) {
	select {
	case <-time.After(retryDelay):
	case <-r.Context().Done():
	}
	http.Redirect(w, r, r.URL.RequestURI(), http.StatusTemporaryRedirect)
}

// RequireLogin redirects requests without a valid session to
// loginPath?next=<request URI> (303) and otherwise stores the session and
// its token in the request context. A token replaced a moment ago is
// answered by RetryReplaced instead.
func RequireLogin(s *Sessions, loginPath string) func(http.Handler) http.Handler {
	return requireLogin(s, loginPath, s.Use)
}

// RequireLoginQuiet is RequireLogin for requests a page makes by itself
// (status fragments, the alert count, the job log): a live session is
// accepted but not extended (Sessions.Look), so an open page cannot keep a
// session past its idle limit (WB-5, spec 5.8).
func RequireLoginQuiet(s *Sessions, loginPath string) func(http.Handler) http.Handler {
	return requireLogin(s, loginPath, s.Look)
}

func requireLogin(s *Sessions, loginPath string, lookup func(string) (Session, bool)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tok, ok := SessionToken(r); ok {
				if sess, ok := lookup(tok); ok {
					ctx := context.WithValue(r.Context(), ctxKey{}, sess)
					ctx = context.WithValue(ctx, tokenCtxKey{}, tok)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
				if s.Replaced(tok) {
					RetryReplaced(w, r)
					return
				}
			}
			http.Redirect(w, r, loginPath+"?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		})
	}
}

// UsernameFrom returns the authenticated username, or "" when absent.
func UsernameFrom(ctx context.Context) string {
	sess, _ := ctx.Value(ctxKey{}).(Session)
	return sess.Username
}

// SessionIDFrom returns the ID of the authenticated session (Session.ID), or
// "" when absent.
func SessionIDFrom(ctx context.Context) string {
	sess, _ := ctx.Value(ctxKey{}).(Session)
	return sess.ID
}

// TokenFrom returns the session token RequireLogin accepted, or "" when
// absent.
func TokenFrom(ctx context.Context) string {
	t, _ := ctx.Value(tokenCtxKey{}).(string)
	return t
}

// SetSessionCookie sets the session cookie for token: Secure and named
// SecureCookieName, since the panel serves its UI over HTTPS only.
func SetSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     SecureCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   true,
	})
}

// ClearSessionCookie expires the session cookie, and the plain one a
// browser may still hold from before HTTPS.
func ClearSessionCookie(w http.ResponseWriter) {
	for _, c := range []*http.Cookie{
		{Name: SecureCookieName, Secure: true},
		{Name: CookieName},
	} {
		c.Path, c.HttpOnly, c.SameSite, c.MaxAge = "/", true, http.SameSiteLaxMode, -1
		http.SetCookie(w, c)
	}
}
