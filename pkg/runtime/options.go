package runtime

import (
	"errors"
	"log/slog"
	"time"
)

type Target interface {
	Group | Runtime
}

type Option[T Target] interface {
	Apply(*T) error
}

type OptionFunc[T Target] func(*T) error

func (f OptionFunc[T]) Apply(target *T) error {
	return f(target)
}

func Logger[T Target](log *slog.Logger) OptionFunc[T] {
	return func(target *T) error {
		switch target := any(target).(type) {
		case *Group:
			target.log = log
		case *Runtime:
			target.log = log
		}

		return nil
	}
}

func Services[T Target](services ...Service) OptionFunc[T] {
	return func(target *T) error {
		switch target := any(target).(type) {
		case *Group:
			target.services = append(target.services, services...)
		case *Runtime:
			target.services = append(target.services, services...)
		}

		return nil
	}
}

func Timeout(timeout time.Duration) OptionFunc[Runtime] {
	return func(target *Runtime) error {
		if timeout <= 0 {
			return errors.New("shutdown timeout must be positive")
		}

		target.timeout = timeout

		return nil
	}
}
