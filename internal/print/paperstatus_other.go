//go:build !linux

package print

func devicePaper(string) PaperState { return PaperUnknown }
