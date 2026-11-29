package jobs

type options struct {
	disabled bool
}

type Option func(*options)

func Disabled(o *options) {
	o.disabled = true
}

func resolveOptions(opts []Option) options {
	var resolved options
	for _, apply := range opts {
		apply(&resolved)
	}
	return resolved
}
