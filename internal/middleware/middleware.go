// Package middleware wraps the public HTTP server.
// A forwarding header is trusted only when the direct peer is in the configured
// proxy list. Any other client is the TCP peer, so it cannot pick the address
// used for rate limiting.
package middleware

import "net/http"

type Middleware func(http.Handler) http.Handler

type MiddlewareChain struct {
	middlewares []Middleware
}

func (c *MiddlewareChain) Use(mw Middleware) {
	c.middlewares = append(c.middlewares, mw)
}

func (c *MiddlewareChain) Apply(handler http.Handler) http.Handler {
	for i := len(c.middlewares) - 1; i >= 0; i-- {
		handler = c.middlewares[i](handler)
	}
	return handler
}
