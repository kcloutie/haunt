package web

import (
	"net/http"
	"net/url"
	"sort"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/store"
)

type providerView struct {
	Name  string
	Label string
	Next  string // URL-encoded ?next= target, empty when none
}

type loginView struct {
	User         *store.User // set by OptionalAuth when already signed in
	CSRF         string
	Active       string // nav tab key; empty on the login page
	Section      string // admin sub-nav section key; always empty here
	PendingCount int    // nav badge field parity; always 0 here (no signed-in admin)
	Providers    []providerView
	Dev          bool
}

// Login serves the public GET /login page listing configured providers.
// ?next= is echoed into each begin link after a same-origin check.
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	names := h.deps.Flow.Providers()
	sort.Strings(names)

	next := r.URL.Query().Get("next")
	view := loginView{
		User: auth.UserFrom(r.Context()),
		CSRF: h.csrf(r),
		Dev:  h.deps.Cfg.Dev,
	}
	for _, n := range names {
		pv := providerView{Name: n, Label: providerLabel(n)}
		if next != "" && auth.SafeRedirect(next) {
			pv.Next = url.QueryEscape(next)
		}
		view.Providers = append(view.Providers, pv)
	}

	if isHX(r) {
		h.renderFragment(w, "login", "content", http.StatusOK, view)
		return
	}
	h.renderPage(w, "login", http.StatusOK, view)
}
