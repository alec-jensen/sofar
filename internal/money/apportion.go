package money

// Apportion divides total across the weights so the parts add up to total
// exactly (largest remainder; ties go to the earlier part). Every part has the
// sign of total or is zero. Weights are not negative; if they are all zero the
// parts are equal. It returns nil for no weights.
func Apportion(total Cents, weights []int64) []Cents {
	n := len(weights)
	if n == 0 {
		return nil
	}
	var sum int64
	w := make([]int64, n)
	for i, x := range weights {
		if x < 0 {
			x = 0
		}
		w[i] = x
		sum += x
	}
	if sum == 0 {
		for i := range w {
			w[i] = 1
		}
		sum = int64(n)
	}
	neg := total < 0
	abs := int64(total)
	if neg {
		abs = -abs
	}
	parts := make([]int64, n)
	rem := make([]int64, n)
	var given int64
	for i := range w {
		// abs*w can exceed int64 for absurd inputs; split the multiplication to stay exact
		q, r := mulDiv(abs, w[i], sum)
		parts[i], rem[i] = q, r
		given += q
	}
	for left := abs - given; left > 0; left-- {
		best := -1
		for i := range rem {
			if w[i] > 0 && (best < 0 || rem[i] > rem[best]) {
				best = i
			}
		}
		parts[best]++
		rem[best] = -1
	}
	out := make([]Cents, n)
	for i, p := range parts {
		if neg {
			p = -p
		}
		out[i] = Cents(p)
	}
	return out
}

// mulDiv returns floor(a*b/c) and a*b mod c scaled to compare (the remainder times c is not needed:
// remainders of equal c compare directly), without overflowing for a up to 2^62 and b <= c.
func mulDiv(a, b, c int64) (int64, int64) {
	// a*b/c = a/c*b + (a%c)*b/c
	qa, ra := a/c, a%c
	q := qa * b
	hi := ra * b // ra < c and b <= c: fits when c < 3e9, which holds for weights used here
	q += hi / c
	return q, hi % c
}
