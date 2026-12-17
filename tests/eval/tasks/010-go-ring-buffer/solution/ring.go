package ring

type Ring struct {
	buf   []int
	start int
	size  int
}

func New(capacity int) *Ring {
	if capacity <= 0 {
		panic("capacity must be positive")
	}
	return &Ring{buf: make([]int, capacity)}
}

func (r *Ring) Push(v int) (int, bool) {
	if r.size < len(r.buf) {
		r.buf[(r.start+r.size)%len(r.buf)] = v
		r.size++
		return 0, false
	}
	evicted := r.buf[r.start]
	r.buf[r.start] = v
	r.start = (r.start + 1) % len(r.buf)
	return evicted, true
}

func (r *Ring) Items() []int {
	out := make([]int, 0, r.size)
	for i := 0; i < r.size; i++ {
		out = append(out, r.buf[(r.start+i)%len(r.buf)])
	}
	return out
}

func (r *Ring) Len() int {
	return r.size
}
