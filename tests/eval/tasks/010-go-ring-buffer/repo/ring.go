package ring

type Ring struct{}

func New(capacity int) *Ring {
	panic("not implemented")
}

func (r *Ring) Push(v int) (evicted int, ok bool) {
	panic("not implemented")
}

func (r *Ring) Items() []int {
	panic("not implemented")
}

func (r *Ring) Len() int {
	panic("not implemented")
}
