//go:build !linux && !darwin && !windows

package extractor

import "errors"

func constrainPDFWorker() error {
	return errors.New("resource-limited PDF extraction is unsupported on this platform")
}
