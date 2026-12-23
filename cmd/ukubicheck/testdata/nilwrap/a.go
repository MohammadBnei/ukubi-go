// Package nilwrap wraps errors that a condition does not prove.
package nilwrap

import (
	"errors"
	"fmt"
	"io"
)

var errBad = errors.New("bad head")

func head() (string, error) { return "", nil }

func refused(n int) error {
	h, err := head()
	if err != nil || h == "" {
		return fmt.Errorf("the base branch: %w", err) // want `^err can be nil here`
	}
	if h, err := head(); n > 3 || (h == "" || err != nil) {
		return fmt.Errorf("%d%%: %w", n, err) // want `^err can be nil here`
	}
	var errs []error
	if err != nil || h == "" {
		errs = append(errs, fmt.Errorf("listed: %w", err)) // want `^err can be nil here`
	}
	if err != nil || h == "" {
		err = fmt.Errorf("wrapped into itself: %w", err) // want `^err can be nil here`
	}
	return nil
}

func passed(n int) error {
	h, err := head()
	if err != nil {
		return fmt.Errorf("alone: %w", err)
	}
	if err != nil && h == "" {
		return fmt.Errorf("both: %w", err)
	}
	if err != nil || errors.Is(err, io.EOF) {
		return fmt.Errorf("the other half asks about it: %w", err)
	}
	if err != nil || h == "" {
		if err != nil {
			return fmt.Errorf("asked again: %w", err)
		}
		return errors.New("no branch")
	}
	if err != nil || h == "x" {
		err = errors.Join(err, io.EOF)
		return fmt.Errorf("assigned: %w", err)
	}
	if err != nil || n == 0 {
		return fmt.Errorf("n %d, err %v", n, err)
	}
	if err != nil || h == "" {
		if err == nil {
			err = errors.New("no branch")
		}
		return fmt.Errorf("given a reason: %w", err)
	}
	if err != nil || h == "" {
		if h == "" {
			return errors.New("no branch")
		}
		return fmt.Errorf("the other half left first: %w", err)
	}
	if err != nil || h == "" {
		switch {
		case err == nil:
			return errors.New("no branch")
		}
		return fmt.Errorf("the nil case left first: %w", err)
	}
	if err != nil || h == "" {
		return fmt.Errorf("%w: %q (%v)", errBad, h, err)
	}
	if err != nil || h == "" {
		return fmt.Errorf("%[2]w: %[1]v", err, errBad)
	}
	return nil
}
