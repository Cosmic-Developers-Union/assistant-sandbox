// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package diffcmd

type opKind byte

const (
	opEq opKind = iota
	opDel
	opIns
)

func myersOps(a, b []int) []opKind {
	out := make([]opKind, 0, len(a)+len(b))
	myersRec(a, b, &out)
	return out
}

func myersRec(a, b []int, out *[]opKind) {

	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	s := 0
	for s < len(a)-p && s < len(b)-p && a[len(a)-1-s] == b[len(b)-1-s] {
		s++
	}
	for i := 0; i < p; i++ {
		*out = append(*out, opEq)
	}
	ma, mb := a[p:len(a)-s], b[p:len(b)-s]
	switch {
	case len(ma) == 0:
		for range mb {
			*out = append(*out, opIns)
		}
	case len(mb) == 0:
		for range ma {
			*out = append(*out, opDel)
		}
	default:
		x, y, ok := bisect(ma, mb)
		if !ok || (x == 0 && y == 0) || (x == len(ma) && y == len(mb)) {

			for range ma {
				*out = append(*out, opDel)
			}
			for range mb {
				*out = append(*out, opIns)
			}
		} else {
			myersRec(ma[:x], mb[:y], out)
			myersRec(ma[x:], mb[y:], out)
		}
	}
	for i := 0; i < s; i++ {
		*out = append(*out, opEq)
	}
}

func bisect(a, b []int) (int, int, bool) {
	n, m := len(a), len(b)
	maxD := (n + m + 1) / 2
	vOff := maxD
	vLen := 2*maxD + 4
	v1 := make([]int, vLen)
	v2 := make([]int, vLen)
	for i := range v1 {
		v1[i] = -1
		v2[i] = -1
	}
	v1[vOff+1] = 0
	v2[vOff+1] = 0
	delta := n - m
	front := delta%2 != 0
	k1start, k1end := 0, 0
	k2start, k2end := 0, 0
	for d := 0; d <= maxD; d++ {

		for k1 := d - k1end; k1 >= -d+k1start; k1 -= 2 {
			ko := vOff + k1
			var x int
			if k1 == -d || (k1 != d && v1[ko-1] < v1[ko+1]) {
				x = v1[ko+1]
			} else {
				x = v1[ko-1] + 1
			}
			y := x - k1
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v1[ko] = x
			switch {
			case x > n:
				k1end += 2
			case y > m:
				k1start += 2
			case front:
				ko2 := vOff + delta - k1
				if ko2 >= 0 && ko2 < vLen && v2[ko2] != -1 {
					if x >= n-v2[ko2] {
						return x, y, true
					}
				}
			}
		}

		for k2 := -d + k2start; k2 <= d-k2end; k2 += 2 {
			ko := vOff + k2
			var x int
			if k2 == -d || (k2 != d && v2[ko-1] < v2[ko+1]) {
				x = v2[ko+1]
			} else {
				x = v2[ko-1] + 1
			}
			y := x - k2
			for x < n && y < m && a[n-x-1] == b[m-y-1] {
				x++
				y++
			}
			v2[ko] = x
			switch {
			case x > n:
				k2end += 2
			case y > m:
				k2start += 2
			case !front:
				ko1 := vOff + delta - k2
				if ko1 >= 0 && ko1 < vLen && v1[ko1] != -1 {
					x1 := v1[ko1]
					y1 := x1 - (delta - k2)
					if x1 >= n-x {
						return x1, y1, true
					}
				}
			}
		}
	}
	return 0, 0, false
}
