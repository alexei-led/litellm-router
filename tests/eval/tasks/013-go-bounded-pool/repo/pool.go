package pool

type Pool struct{}

func New(limit int) *Pool {
	panic("not implemented")
}

func (p *Pool) Go(fn func() error) {
	panic("not implemented")
}

func (p *Pool) Wait() error {
	panic("not implemented")
}

func (p *Pool) TryGo(fn func() error) bool {
	panic("not implemented")
}
