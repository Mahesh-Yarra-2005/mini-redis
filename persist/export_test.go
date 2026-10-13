package persist

// SetRewriteHook lets tests fail a rewrite at a named step.
func SetRewriteHook(fn func(step string) error) {
	rewriteHook = fn
}
