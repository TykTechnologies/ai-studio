package compress

// loopSteps counts the iterations of a loop that looks ahead or back in its
// input, so a test can hold the loop to one pass without timing it. A nil
// loopSteps counts nothing.
type loopSteps struct{ n int }

func (l *loopSteps) add(n int) {
	if l != nil {
		l.n += n
	}
}
