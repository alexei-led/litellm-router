package closures

func MakeClosures(n int) []func() int {
	var funcs []func() int
	for i := 0; i < n; i++ {
		funcs = append(funcs, func() int { return i })
	}
	return funcs
}
