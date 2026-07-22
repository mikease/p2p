//go:build !windows

package filetransfer

import (
	"errors"
	"os"
)

func replaceCompletedFile(source, destination string, allowOverwrite bool) error {
	if allowOverwrite {
		return os.Rename(source, destination)
	}
	if err := os.Link(source, destination); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errors.New("destination already exists")
		}
		return err
	}
	return os.Remove(source)
}
