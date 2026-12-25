package pages

import "testing"

// onePayment is a sale with one payment: this refund, what is recorded, the others.
func onePayment(amount, recorded int64, more func(*refundPicture)) refundPicture {
	p := refundPicture{This: weighed{Amount: amount}, Payments: []refundPayment{{Recorded: recorded}}}
	if more != nil {
		more(&p)
	}
	return p
}

func paidOn(at int, amounts ...int64) (l []weighed) {
	for _, a := range amounts {
		l = append(l, weighed{a, at})
	}
	return l
}

func TestRefundPicture_Judge(t *testing.T) {
	const a, none, unclear, below = refundMissing, refundNotMissing, refundUnclear, refundBelow
	for name, c := range map[string]struct {
		p     refundPicture
		total int64
		want  refundResult
	}{
		"nothing at the provider":         {onePayment(100, 0, nil), 0, none},
		"less than booked":                {onePayment(100, 200, nil), 100, below},
		"equal":                           {onePayment(100, 200, nil), 200, none},
		"this one":                        {onePayment(100, 200, nil), 300, a},
		"a part of it":                    {onePayment(100, 0, nil), 40, unclear},
		"more than it":                    {onePayment(100, 0, nil), 140, unclear},
		"another open one":                {onePayment(100, 0, func(p *refundPicture) { p.Open = paidOn(0, 250) }), 250, none},
		"both":                            {onePayment(100, 0, func(p *refundPicture) { p.Open = paidOn(0, 250) }), 350, a},
		"100+200 or 300":                  {onePayment(100, 0, func(p *refundPicture) { p.Open = paidOn(0, 200, 300) }), 300, unclear},
		"equal amounts, one made":         {onePayment(100, 0, func(p *refundPicture) { p.Open = paidOn(0, 100) }), 100, a},
		"equal amounts, or a double one":  {onePayment(100, 0, func(p *refundPicture) { p.Open = paidOn(0, 100, 200) }), 200, unclear},
		"a confirmed one not booked":      {onePayment(100, 0, func(p *refundPicture) { p.Payments[0].Sure = 100 }), 100, none},
		"a confirmed one, and this":       {onePayment(100, 0, func(p *refundPicture) { p.Payments[0].Sure = 100 }), 200, a},
		"a closed one is not looked at":   {onePayment(100, 0, func(p *refundPicture) { p.Closed = paidOn(0, 100) }), 100, a},
		"only a closed one fits":          {onePayment(100, 0, func(p *refundPicture) { p.Closed = paidOn(0, 70) }), 70, none},
		"closed ones would fit too":       {onePayment(100, 0, func(p *refundPicture) { p.Closed = paidOn(0, 40, 60) }), 100, a},
		"a closed one and this":           {onePayment(100, 0, func(p *refundPicture) { p.Closed = paidOn(0, 70) }), 170, a},
		"another made in part":            {onePayment(100, 0, func(p *refundPicture) { p.Parts = 300 }), 50, none},
		"another made in part, this too?": {onePayment(100, 0, func(p *refundPicture) { p.Parts = 300 }), 150, unclear},
		"another whole, and this":         {onePayment(100, 0, func(p *refundPicture) { p.Parts = 300 }), 400, a},
		"itself in part":                  {onePayment(100, 0, func(p *refundPicture) { p.Partial, p.This.On, p.Split = true, -1, []int64{100} }), 40, unclear},
		"itself in part, nothing shown":   {onePayment(100, 0, func(p *refundPicture) { p.Partial, p.This.On, p.Split = true, -1, []int64{100} }), 0, unclear},
		"itself in part, now whole":       {onePayment(100, 0, func(p *refundPicture) { p.Partial, p.This.On, p.Split = true, -1, []int64{100} }), 100, a},
		"too many to weigh":               {onePayment(100, 0, func(p *refundPicture) { p.Open = make([]weighed, refundOpenMax+1) }), 100, unclear},
	} {
		if got, _ := c.p.Judge([]int64{c.total}); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

// Two payments: every one of them has to be explained.
func TestRefundPicture_JudgeTwoPayments(t *testing.T) {
	two := func(on int, rec0, rec1, loose int64) refundPicture {
		return refundPicture{This: weighed{100, on}, Method: "m", Payments: []refundPayment{{Method: "m", Recorded: rec0}, {Method: "m", Recorded: rec1}}, Loose: loose}
	}
	split := two(-1, 0, 0, 0)
	split.Split = []int64{70, 30}
	otherMethod := two(-1, 0, 0, 0)
	otherMethod.Payments[1].Method = "n"
	openB := two(0, 0, 0, 0)
	openB.Open = paidOn(1, 100)
	eitherOne := two(-1, 0, 0, 0) // a third refund was made in part
	eitherOne.Open, eitherOne.Parts = append(paidOn(0, 150), paidOn(1, 150)...), 50
	for name, c := range map[string]struct {
		p      refundPicture
		totals []int64
		want   refundResult
		place  int
	}{
		"on the first":                         {two(0, 0, 100, 0), []int64{100, 100}, refundMissing, asSent},
		"equal":                                {two(0, 0, 100, 0), []int64{0, 100}, refundNotMissing, noPlace},
		"equal in sum only":                    {two(0, 0, 100, 0), []int64{100, 0}, refundBelow, noPlace},
		"missing on the other one":             {two(0, 0, 0, 0), []int64{0, 100}, refundUnclear, noPlace},
		"one unclear":                          {two(0, 0, 0, 0), []int64{100, 30}, refundUnclear, noPlace},
		"the same amount on the other payment": {openB, []int64{0, 100}, refundNotMissing, noPlace},
		"payment not known":                    {two(-1, 0, 0, 0), []int64{0, 100}, refundMissing, 1},
		"not known, in two parts":              {two(-1, 0, 0, 0), []int64{50, 50}, refundUnclear, noPlace},
		"split as it was sent":                 {split, []int64{70, 30}, refundMissing, asSent},
		"on a payment of another method":       {otherMethod, []int64{0, 100}, refundUnclear, noPlace},
		"another till's return anywhere":       {two(0, 0, 0, 50), []int64{100, 50}, refundMissing, asSent},
		"that return is not there":             {two(0, 0, 0, 50), []int64{0, 0}, refundBelow, noPlace},
		"both unknown, on two payments":        {two(-1, 0, 0, 100), []int64{100, 100}, refundUnclear, noPlace},
		"made, on one or the other":            {eitherOne, []int64{150, 150}, refundUnclear, noPlace},
		"one total for two":                    {two(0, 0, 0, 0), []int64{100}, refundUnclear, noPlace},
	} {
		if got, place := c.p.Judge(c.totals); got != c.want || place != c.place {
			t.Errorf("%s: %s at %d, want %s at %d", name, got, place, c.want, c.place)
		}
	}
}
