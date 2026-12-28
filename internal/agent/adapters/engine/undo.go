package engine

type undoStack []func()

func (s *undoStack) push(f func()) { *s = append(*s, f) }

func (s *undoStack) run() {
	for i := len(*s) - 1; i >= 0; i-- {
		(*s)[i]()
	}
	*s = nil
}
