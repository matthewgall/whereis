package server

import (
	"context"

	"whereis.gall.family/internal/store"
)

type ctxKey int

const (
	ctxKeyUsername ctxKey = iota
	ctxKeyCredential
)

func withUsername(ctx context.Context, username string) context.Context {
	return context.WithValue(ctx, ctxKeyUsername, username)
}

func usernameFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyUsername).(string)
	return v
}

func withCredential(ctx context.Context, cred *store.DeviceCredential) context.Context {
	return context.WithValue(ctx, ctxKeyCredential, cred)
}

func credentialFromContext(ctx context.Context) *store.DeviceCredential {
	v, _ := ctx.Value(ctxKeyCredential).(*store.DeviceCredential)
	return v
}
