package bidilevel

import (
	"bufio"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// levels resolves one unwrapped line.
func levels(line []rune, base int8) ([]int8, error) {
	p, err := Resolve(line, base)
	if err != nil {
		return nil, err
	}
	return p.Levels(nil), nil
}

// The cases come from Unicode's BidiCharacterTest.txt (a trimmed copy in
// testdata). To run the full file, point UT_BIDI_TEST_FILE at it.
func TestUnicodeBidiCharacterTest(t *testing.T) {
	path := os.Getenv("UT_BIDI_TEST_FILE")
	if path == "" {
		path = "testdata/BidiCharacterTest.txt"
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cases, bad := 0, 0
	s := bufio.NewScanner(f)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		line := s.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		fields := strings.Split(line, ";")
		var text []rune
		for _, h := range strings.Fields(fields[0]) {
			v, err := strconv.ParseInt(h, 16, 32)
			if err != nil {
				t.Fatal(err)
			}
			text = append(text, rune(v))
		}
		base := Auto
		switch fields[1] {
		case "0":
			base = LeftToRight
		case "1":
			base = RightToLeft
		}
		got, err := levels(text, base)
		if err != nil {
			t.Fatal(err)
		}
		cases++
		for i, w := range strings.Fields(fields[3]) {
			if w == "x" { // removed by rule X9
				continue
			}
			if v, _ := strconv.Atoi(w); int8(v) != got[i] {
				bad++
				if bad <= 5 {
					t.Errorf("%s base %s: levels %v, want %s", fields[0], fields[1], got, fields[3])
				}
				break
			}
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("cases %d, failed %d", cases, bad)
	if bad > 0 || cases < 2000 {
		t.Errorf("cases %d, failed %d", cases, bad)
	}
}

func TestResolve_LineBreakResetsTrailingSpace(t *testing.T) {
	text := []rune("abc אבג def")
	p, err := Resolve(text, LeftToRight)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := p.Levels([]int{8, len(text)})[7], int8(0); got != want {
		t.Errorf("trailing space of a line: level %d, want %d", got, want)
	}
	if one, _ := levels(text, LeftToRight); !slices.Equal(one, p.Levels(nil)) {
		t.Error("levels and Resolve disagree")
	}
	if lv, err := levels(nil, Auto); lv != nil || err != nil {
		t.Errorf("empty line: %v, %v", lv, err)
	}
}
