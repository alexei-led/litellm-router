package pool

import (
	"errors"
	"sync"
)

type Pool struct {
	sem  chan struct{}
	wg   sync.WaitGroup
	mu   sync.Mutex
	errs []error
}

func New(limit int) *Pool {
	if limit <= 0 {
		panic("limit must be positive")
	}
	return &Pool{sem: make(chan struct{}, limit)}
}

func (p *Pool) start(fn func() error) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer func() { <-p.sem }()
		if err := fn(); err != nil {
			p.mu.Lock()
			p.errs = append(p.errs, err)
			p.mu.Unlock()
		}
	}()
}

func (p *Pool) Go(fn func() error) {
	p.sem <- struct{}{}
	p.start(fn)
}

func (p *Pool) TryGo(fn func() error) bool {
	select {
	case p.sem <- struct{}{}:
		p.start(fn)
		return true
	default:
		return false
	}
}

func (p *Pool) Wait() error {
	p.wg.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	return errors.Join(p.errs...)
}
