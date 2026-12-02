//go:build tsecryptovision && android

package cryptovision

import "github.com/universaltill/universal-till/internal/fiscal/tse"

func osClassify(err error) (tse.Kind, bool) { return androidErrnoKind(err) }
