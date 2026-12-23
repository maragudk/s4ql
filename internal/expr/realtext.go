package expr

import (
	"math"
	"math/bits"
	"strconv"
)

// realText of f, which is finite, as SQLite writes a real where it reads one as text: with a point or
// an exponent, and the digits of printf("%!.17g"), which are the 17 most significant ones without the
// zeros at their end, or fewer where those are the nearest to f and round to it, as in 49.47. The
// digits are not always the shortest that give f, nor always the nearest 17, so this follows SQLite's
// own arithmetic step for step (vdbeMemRenderNum, sqlite3FpDecode, and what they call in sqlite3.c of
// the pinned version). [strconv] rounds in another way.
func realText(f float64) string {
	digits, point := realDigits(math.Abs(f))
	b := make([]byte, 0, 24)
	if f < 0 {
		b = append(b, '-')
	}
	switch exponent := point - 1; {
	case exponent < -4 || exponent > 16:
		b = append(append(b, digits[0], '.'), digits[1:]...)
		if len(digits) == 1 {
			b = append(b, '0')
		}
		b = append(b, 'e', '+')
		if exponent < 0 {
			b[len(b)-1] = '-'
			exponent = -exponent
		}
		if exponent < 10 {
			b = append(b, '0')
		}
		b = strconv.AppendInt(b, int64(exponent), 10)
	case point <= 0:
		b = append(b, "0."...)
		for range -point {
			b = append(b, '0')
		}
		b = append(b, digits...)
	default:
		for i := range max(point, len(digits)) {
			if i == point {
				b = append(b, '.')
			}
			if i < len(digits) {
				b = append(b, digits[i])
			} else {
				b = append(b, '0')
			}
		}
		if point >= len(digits) {
			b = append(b, ".0"...)
		}
	}
	return string(b)
}

// realDigits of f, which is finite and not negative: its significant decimal digits, without a zero at
// their end, and where the point is in them, as sqlite3FpDecode gives them for 17 digits.
func realDigits(f float64) (string, int) {
	if f == 0 {
		return "0", 1
	}
	// f is m * 2^e, with the highest bit of m set.
	m := math.Float64bits(f)
	e := int(m >> 52)
	m &= 1<<52 - 1
	if e == 0 {
		n := bits.LeadingZeros64(m)
		m <<= n
		e = -1074 - n
	} else {
		m = m<<11 | 1<<63
		e -= 1086
	}
	// f is about d * 10^p, with 18 digits of d or more.
	p := 17 - (e+63)*78913>>18
	power, _ := powerOfTen(p)
	h, _ := bits.Mul64(m, power)
	h >>= -(e + p*108853>>15 + 2)
	d := (h + h<<1&2) >> 1
	p = -p

	z := strconv.AppendUint(nil, d, 10)
	n := len(z)
	point := n + p
	if n > 17 {
		round := 17
		// Fewer digits where those before a run of 9s, one up, or before a run of 0s give f back.
		switch {
		case z[15] == '9' && z[14] == '9':
			j := 14
			for j > 0 && z[j-1] == '9' {
				j--
			}
			v := uint64(1)
			if j > 0 {
				v = number(z[:j]) + 1
			}
			if realOf(v, p+n-j) == f {
				round = j + 1
			}
		case point >= n || z[15] == '0' && z[14] == '0' && z[13] == '0':
			j := 13
			for z[j-1] == '0' {
				j--
			}
			if realOf(number(z[:j]), p+n-j) == f {
				round = j + 1
			}
		}
		up := z[round] >= '5'
		z = z[:round]
		for j := round - 1; up; j-- {
			if j < 0 {
				z = append([]byte{'1'}, z...)
				point++
				break
			}
			if z[j]++; z[j] <= '9' {
				break
			}
			z[j] = '0'
		}
	}
	for z[len(z)-1] == '0' {
		z = z[:len(z)-1]
	}
	return string(z), point
}

// number that the decimal digits z write.
func number(z []byte) uint64 {
	var v uint64
	for _, c := range z {
		v = v*10 + uint64(c-'0')
	}
	return v
}

// realOf d * 10^p, for a d above 0, as sqlite3Fp10Convert2 gives it.
func realOf(d uint64, p int) float64 {
	switch {
	case p < -348:
		return 0
	case p > 347:
		return math.Inf(1)
	}
	b := bits.Len64(d)
	lp := p * 108853 >> 15
	e := 53 - b - lp
	if e > 1074 {
		if e >= 1130 {
			return 0
		}
		e = 1074
	}
	s := -(e - (64 - b) + lp + 3)
	power, low := powerOfTen(p)
	if low != 0 {
		power++
		low = ^low
	}
	x := d << (64 - b)
	hi, lo := bits.Mul64(x, power)
	mid1 := uint32(lo >> 32)
	sticky := uint64(1)
	if hi&(1<<s-1) == 0 {
		h, _ := bits.Mul64(x, uint64(low)<<32)
		mid2 := uint32(h >> 32)
		sticky = 0
		if mid1-mid2 > 1 {
			sticky = 1
		}
		if mid1 < mid2 {
			hi--
		}
	}
	u := hi>>s | sticky
	if u >= 1<<55-2 {
		u = u>>1 | u&1
		e--
	}
	m := (u + 1 + u>>2&1) >> 2
	if e <= -972 {
		return math.Inf(1)
	}
	if m&(1<<52) != 0 {
		m = m&^(1<<52) | uint64(1075-e)<<52
	}
	return math.Float64frombits(m)
}

// powerOfTen gives the 64 most significant bits of 10^p, for p from -348 to 347, and the 32 after them,
// as powerOfTen of sqlite3.c gives them.
func powerOfTen(p int) (uint64, uint32) {
	if p >= 0 && p < 27 {
		return tens[p], 0
	}
	if p == -1 {
		return scales[13], scalesLow[13]
	}
	g, n := p/27, p%27
	if n < 0 {
		g--
		n += 27
	}
	s, low := scales[g+13], scalesLow[g+13]
	if n == 0 {
		return s, low
	}
	// The upper 96 bits of the product of the 96 bits of s and low with the 64 of tens[n].
	hi, lo := bits.Mul64(s, tens[n])
	h, l := bits.Mul64(uint64(low), tens[n])
	lo, carry := bits.Add64(lo, h<<32|l>>32, 0)
	hi += carry
	low = uint32(lo >> 32)
	if hi>>63 == 0 {
		hi = hi<<1 | uint64(low>>31)
		low = low<<1 | 1
	}
	return hi, low
}

// tens are the most significant bits of 10^0 to 10^26.
var tens = [...]uint64{
	0x8000000000000000, // 1.0e+0
	0xa000000000000000, // 1.0e+1
	0xc800000000000000, // 1.0e+2
	0xfa00000000000000, // 1.0e+3
	0x9c40000000000000, // 1.0e+4
	0xc350000000000000, // 1.0e+5
	0xf424000000000000, // 1.0e+6
	0x9896800000000000, // 1.0e+7
	0xbebc200000000000, // 1.0e+8
	0xee6b280000000000, // 1.0e+9
	0x9502f90000000000, // 1.0e+10
	0xba43b74000000000, // 1.0e+11
	0xe8d4a51000000000, // 1.0e+12
	0x9184e72a00000000, // 1.0e+13
	0xb5e620f480000000, // 1.0e+14
	0xe35fa931a0000000, // 1.0e+15
	0x8e1bc9bf04000000, // 1.0e+16
	0xb1a2bc2ec5000000, // 1.0e+17
	0xde0b6b3a76400000, // 1.0e+18
	0x8ac7230489e80000, // 1.0e+19
	0xad78ebc5ac620000, // 1.0e+20
	0xd8d726b7177a8000, // 1.0e+21
	0x878678326eac9000, // 1.0e+22
	0xa968163f0a57b400, // 1.0e+23
	0xd3c21bcecceda100, // 1.0e+24
	0x84595161401484a0, // 1.0e+25
	0xa56fa5b99019a5c8, // 1.0e+26
}

// scales are the most significant bits of 10^(27*(i-13)) for the i-th of them, and of 10^-1 in the place of 10^0.
var scales = [...]uint64{
	0x8049a4ac0c5811ae, // 1.0e-351
	0xcf42894a5dce35ea, // 1.0e-324
	0xa76c582338ed2621, // 1.0e-297
	0x873e4f75e2224e68, // 1.0e-270
	0xda7f5bf590966848, // 1.0e-243
	0xb080392cc4349dec, // 1.0e-216
	0x8e938662882af53e, // 1.0e-189
	0xe65829b3046b0afa, // 1.0e-162
	0xba121a4650e4ddeb, // 1.0e-135
	0x964e858c91ba2655, // 1.0e-108
	0xf2d56790ab41c2a2, // 1.0e-81
	0xc428d05aa4751e4c, // 1.0e-54
	0x9e74d1b791e07e48, // 1.0e-27
	0xcccccccccccccccc, // 1.0e-1
	0xcecb8f27f4200f3a, // 1.0e+27
	0xa70c3c40a64e6c51, // 1.0e+54
	0x86f0ac99b4e8dafd, // 1.0e+81
	0xda01ee641a708de9, // 1.0e+108
	0xb01ae745b101e9e4, // 1.0e+135
	0x8e41ade9fbebc27d, // 1.0e+162
	0xe5d3ef282a242e81, // 1.0e+189
	0xb9a74a0637ce2ee1, // 1.0e+216
	0x95f83d0a1fb69cd9, // 1.0e+243
	0xf24a01a73cf2dccf, // 1.0e+270
	0xc3b8358109e84f07, // 1.0e+297
	0x9e19db92b4e31ba9, // 1.0e+324
}

// scalesLow are the 32 bits after each of [scales].
var scalesLow = [...]uint32{
	0x205b896d, // 1.0e-351
	0x52064cad, // 1.0e-324
	0xaf2af2b8, // 1.0e-297
	0x5a7744a7, // 1.0e-270
	0xaf39a475, // 1.0e-243
	0xbd8d794e, // 1.0e-216
	0x547eb47b, // 1.0e-189
	0x0cb4a5a3, // 1.0e-162
	0x92f34d62, // 1.0e-135
	0x3a6a07f9, // 1.0e-108
	0xfae27299, // 1.0e-81
	0xaa97e14c, // 1.0e-54
	0x775ea265, // 1.0e-27
	0xcccccccc, // 1.0e-1
	0x00000000, // 1.0e+27
	0x999090b6, // 1.0e+54
	0x69a028bb, // 1.0e+81
	0xe80e6f48, // 1.0e+108
	0x5ec05dd0, // 1.0e+135
	0x14588f14, // 1.0e+162
	0x8f1668c9, // 1.0e+189
	0x6d953e2c, // 1.0e+216
	0x4abdaf10, // 1.0e+243
	0xbc633b39, // 1.0e+270
	0x0a862f81, // 1.0e+297
	0x6c07a2c2, // 1.0e+324
}
