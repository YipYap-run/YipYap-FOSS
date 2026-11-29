package api

import (
	"context"
	"net/http"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
	"github.com/YipYap-run/YipYap-FOSS/internal/auth"
	"github.com/YipYap-run/YipYap-FOSS/internal/bus"
	"github.com/YipYap-run/YipYap-FOSS/internal/crypto"
	"github.com/YipYap-run/YipYap-FOSS/internal/mailer"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/go-chi/chi/v5"
)

func registerProRoutes(r chi.Router, s store.Store, _ *auth.JWTIssuer, authMW func(http.Handler) http.Handler, _ bus.Bus, _ interface{}, _ string, _ string, _ interface{}, _ *crypto.Envelope, _ opsAuth, _ chi.Router, hasher *auth.APIKeyHasher, _ *mailer.Mailer, _ handlers.TestSender, _ func(context.Context, string) error, _ *handlers.StatusPageCache, _ *handlers.Extensions) {
	// FOSS: teams, schedules, OIDC, and billing are not available.
	// API keys are shared across all editions.
	orgH := handlers.NewOrgHandlerWithHasher(s, hasher)
	r.Group(func(r chi.Router) {
		r.Use(authMW)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession())
			r.Use(middleware.RequireRole("owner", "admin"))
			r.Get("/org/api-keys/scopes", orgH.ListAPIKeyScopes)
			r.Get("/org/api-keys", orgH.ListAPIKeys)
			r.Post("/org/api-keys", orgH.CreateAPIKey)
			r.Delete("/org/api-keys/{id}", orgH.DeleteAPIKey)
		})
	})
}
