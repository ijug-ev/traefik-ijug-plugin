package tarpit

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	tarpitFor = 15 * time.Second
	entryTTL  = 24 * time.Hour
)

// Config is the plugin configuration.
type Config struct{}

// CreateConfig creates the default plugin configuration.
func CreateConfig() *Config { return &Config{} }

type visit struct {
	first time.Time
	last  time.Time
}

type tarpit struct {
	next   http.Handler
	mu     sync.Mutex
	visits map[string]visit
}

// New creates the Traefik middleware.
func New(_ context.Context, next http.Handler, _ *Config, _ string) (http.Handler, error) {
	return &tarpit{next: next, visits: make(map[string]visit)}, nil
}

// ServeHTTP applies the tarpit to new or recently seen IP addresses.
func (p *tarpit) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	now := time.Now()
	ip := remoteIP(req.RemoteAddr)

	p.mu.Lock()
	for key, v := range p.visits {
		if now.Sub(v.last) >= entryTTL {
			delete(p.visits, key)
		}
	}

	v, ok := p.visits[ip]
	if !ok {
		p.visits[ip] = visit{first: now, last: now}
		p.mu.Unlock()
		reject(rw, tarpitFor)
		return
	}

	v.last = now
	p.visits[ip] = v
	elapsed := now.Sub(v.first)
	p.mu.Unlock()

	if elapsed < tarpitFor {
		reject(rw, tarpitFor-elapsed)
		return
	}

	p.next.ServeHTTP(rw, req)
}

func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

func reject(rw http.ResponseWriter, wait time.Duration) {
	seconds := int((wait + time.Second - 1) / time.Second)
	rw.Header().Set("Retry-After", strconv.Itoa(seconds))
	http.Error(rw, http.StatusText(http.StatusTooManyRequests), http.StatusTooManyRequests)
}
