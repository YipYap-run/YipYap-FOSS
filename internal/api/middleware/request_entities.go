package middleware

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type requestEntitiesKey struct{}

type requestEntities struct {
	mu    sync.Mutex
	users map[string]domain.User
	orgs  map[string]domain.Org
}

func WithRequestEntities(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entities := &requestEntities{users: map[string]domain.User{}, orgs: map[string]domain.Org{}}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestEntitiesKey{}, entities)))
	})
}

func RequestUser(ctx context.Context, s store.Store, id string) (*domain.User, error) {
	return memoised(ctx, id, usersOf, cloneUser, s.Users().GetByID)
}

func RequestOrg(ctx context.Context, s store.Store, id string) (*domain.Org, error) {
	return memoised(ctx, id, orgsOf, cloneOrg, s.Orgs().GetByID)
}

func RememberRequestUser(ctx context.Context, u *domain.User) {
	remember(ctx, u.ID, u, usersOf, cloneUser)
}

func RememberRequestOrg(ctx context.Context, o *domain.Org) {
	remember(ctx, o.ID, o, orgsOf, cloneOrg)
}

func cloneTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	copied := *t
	return &copied
}

func cloneUser(u domain.User) domain.User {
	u.EmailVerifiedAt = cloneTime(u.EmailVerifiedAt)
	u.EmailVerificationSentAt = cloneTime(u.EmailVerificationSentAt)
	u.EmailVerificationResendWindowStarted = cloneTime(u.EmailVerificationResendWindowStarted)
	u.PendingEmailRequestedAt = cloneTime(u.PendingEmailRequestedAt)
	u.DisabledAt = cloneTime(u.DisabledAt)
	u.DeletedAt = cloneTime(u.DeletedAt)
	return u
}

func cloneOrg(o domain.Org) domain.Org {
	o.PaidGraceUntil = cloneTime(o.PaidGraceUntil)
	return o
}

func ForgetRequestUser(ctx context.Context, id string) {
	forget(ctx, id, usersOf)
}

func ForgetRequestOrg(ctx context.Context, id string) {
	forget(ctx, id, orgsOf)
}

func usersOf(e *requestEntities) map[string]domain.User { return e.users }

func orgsOf(e *requestEntities) map[string]domain.Org { return e.orgs }

func entitiesFrom(ctx context.Context) *requestEntities {
	e, _ := ctx.Value(requestEntitiesKey{}).(*requestEntities)
	return e
}

func memoised[T any](ctx context.Context, id string, table func(*requestEntities) map[string]T, clone func(T) T, load func(context.Context, string) (*T, error)) (*T, error) {
	e := entitiesFrom(ctx)
	if e == nil {
		return load(ctx, id)
	}
	e.mu.Lock()
	cached, ok := table(e)[id]
	e.mu.Unlock()
	if ok {
		handed := clone(cached)
		return &handed, nil
	}
	loaded, err := load(ctx, id)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	table(e)[id] = clone(*loaded)
	e.mu.Unlock()
	return loaded, nil
}

func remember[T any](ctx context.Context, id string, v *T, table func(*requestEntities) map[string]T, clone func(T) T) {
	e := entitiesFrom(ctx)
	if e == nil || v == nil {
		return
	}
	e.mu.Lock()
	table(e)[id] = clone(*v)
	e.mu.Unlock()
}

func forget[T any](ctx context.Context, id string, table func(*requestEntities) map[string]T) {
	e := entitiesFrom(ctx)
	if e == nil {
		return
	}
	e.mu.Lock()
	delete(table(e), id)
	e.mu.Unlock()
}
