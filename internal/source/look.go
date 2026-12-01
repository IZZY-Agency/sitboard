package source

import (
	"context"
	"sync"
)

// look is what one Leftovers look learned once for all its repos (OncePerLook).
type look struct {
	mu   sync.Mutex
	done map[string]error
}

type lookKey struct{}

// WithLook marks ctx as one Leftovers look: OncePerLook under it runs each
// key's check once and gives every later caller the same answer.
func WithLook(ctx context.Context) context.Context {
	return context.WithValue(ctx, lookKey{}, &look{done: map[string]error{}})
}

// OncePerLook runs check the first time key is asked under ctx's look, and
// returns its answer to every caller after it; a check that ended with ctx
// is not kept. Without a look (a caller outside one), check runs every time.
func OncePerLook(ctx context.Context, key string, check func() error) error {
	l, _ := ctx.Value(lookKey{}).(*look)
	if l == nil {
		return check()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err, ok := l.done[key]; ok {
		return err
	}
	err := check()
	if ctx.Err() == nil {
		l.done[key] = err
	}
	return err
}
