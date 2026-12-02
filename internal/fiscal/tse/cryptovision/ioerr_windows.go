//go:build tsecryptovision && windows

package cryptovision

import "github.com/universaltill/universal-till/internal/fiscal/tse"

// osClassify is called first by classifyIO.
func osClassify(err error) (tse.Kind, bool) { return winClassify(err) }
