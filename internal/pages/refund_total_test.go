package pages

import "testing"

func TestRefundPicture_Judge(t *testing.T) {
	const a, none, unclear = refundMissing, refundNotMissing, refundUnclear
	for name, c := range map[string]struct {
		p     refundPicture
		total int64
		want  refundResult
	}{
		"nothing at the provider":         {refundPicture{Amount: 100}, 0, none},
		"less than booked":                {refundPicture{Amount: 100, Recorded: 200}, 100, none},
		"equal":                           {refundPicture{Amount: 100, Recorded: 200}, 200, none},
		"this one":                        {refundPicture{Amount: 100, Recorded: 200}, 300, a},
		"a part of it":                    {refundPicture{Amount: 100}, 40, unclear},
		"more than it":                    {refundPicture{Amount: 100}, 140, unclear},
		"another open one":                {refundPicture{Amount: 100, Open: []int64{250}}, 250, none},
		"both":                            {refundPicture{Amount: 100, Open: []int64{250}}, 350, a},
		"100+200 or 300":                  {refundPicture{Amount: 100, Open: []int64{200, 300}}, 300, unclear},
		"equal amounts, one made":         {refundPicture{Amount: 100, Open: []int64{100}}, 100, a},
		"equal amounts, or a double one":  {refundPicture{Amount: 100, Open: []int64{100, 200}}, 200, unclear},
		"a confirmed one not booked":      {refundPicture{Amount: 100, Sure: 100}, 100, none},
		"a confirmed one, and this":       {refundPicture{Amount: 100, Sure: 100}, 200, a},
		"a closed one is not looked at":   {refundPicture{Amount: 100, Closed: []int64{100}}, 100, a},
		"only a closed one fits":          {refundPicture{Amount: 100, Closed: []int64{70}}, 70, none},
		"closed ones would fit too":       {refundPicture{Amount: 100, Closed: []int64{40, 60}}, 100, a},
		"a closed one and this":           {refundPicture{Amount: 100, Closed: []int64{70}}, 170, a},
		"another made in part":            {refundPicture{Amount: 100, Parts: 300}, 50, none},
		"another made in part, this too?": {refundPicture{Amount: 100, Parts: 300}, 150, unclear},
		"another whole, and this":         {refundPicture{Amount: 100, Parts: 300}, 400, a},
		"itself in part":                  {refundPicture{Amount: 100, Partial: true}, 40, unclear},
		"itself in part, nothing shown":   {refundPicture{Amount: 100, Partial: true}, 0, unclear},
		"itself in part, now whole":       {refundPicture{Amount: 100, Partial: true}, 100, a},
		"too many to weigh":               {refundPicture{Amount: 100, Open: make([]int64, refundOpenMax+1)}, 100, unclear},
	} {
		if got := c.p.Judge(c.total); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}
