package state

import (
	"fmt"
	"strings"
)

// Fractional order keys adapted from rocicorp/fractional-indexing (CC0 1.0, https://github.com/rocicorp/fractional-indexing), David Greenspan's algorithm.

const (
	kanbanRankDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	kanbanIntDigits  = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	kanbanRankZero   = byte('0')
)

var (
	kanbanSmallestInt = string(kanbanIntDigits[0]) + strings.Repeat(string(kanbanRankZero), len(kanbanIntDigits)/2)
	kanbanRankLookup  [256]int
	kanbanIntLookup   [256]int
)

func init() {
	for i := 0; i < len(kanbanRankDigits); i++ {
		kanbanRankLookup[kanbanRankDigits[i]] = i
	}
	for i := 0; i < len(kanbanIntDigits); i++ {
		kanbanIntLookup[kanbanIntDigits[i]] = i
	}
}

// kanbanGetIntegerLength returns the length of the integer part marked by head.
func kanbanGetIntegerLength(head byte) int {
	i := kanbanIntLookup[head]
	if i >= 0 && i < len(kanbanIntDigits) && kanbanIntDigits[i] == head {
		half := len(kanbanIntDigits) / 2
		if i < half {
			return half - i + 1
		}
		return i - half + 2
	}
	panic(fmt.Errorf("state: invalid order key head: %c", head))
}

func kanbanGetIntegerPart(key string) string {
	if key == "" {
		panic("state: empty order key")
	}
	length := kanbanGetIntegerLength(key[0])
	if length > len(key) {
		panic(fmt.Errorf("state: invalid order key: %s", key))
	}
	return key[:length]
}

func kanbanValidateInteger(x string) {
	if kanbanGetIntegerLength(x[0]) != len(x) {
		panic(fmt.Errorf("state: invalid integer part of order key: %s", x))
	}
}

func kanbanIsSmallestInteger(key string) bool {
	return key == kanbanSmallestInt
}

func kanbanValidateOrderKey(key string) {
	if kanbanIsSmallestInteger(key) {
		panic(fmt.Errorf("state: invalid order key: %s", key))
	}
	ip := kanbanGetIntegerPart(key)
	if strings.HasSuffix(key[len(ip):], string(kanbanRankZero)) {
		panic(fmt.Errorf("state: invalid order key: %s", key))
	}
}

// kanbanMidpoint returns a fractional key strictly between a and b.
// b == nil represents the open end; non-nil b (including "") is an upper bound.
func kanbanMidpoint(a string, b *string) string {
	if b != nil && a >= *b {
		panic(fmt.Errorf("state: midpoint a >= b: %s >= %s", a, *b))
	}
	if strings.HasSuffix(a, string(kanbanRankZero)) || (b != nil && strings.HasSuffix(*b, string(kanbanRankZero))) {
		panic("state: trailing zero in order key")
	}
	if b != nil && *b != "" {
		n := 0
		for n < len(*b) {
			ab := kanbanRankZero
			if n < len(a) {
				ab = a[n]
			}
			if ab != (*b)[n] {
				break
			}
			n++
		}
		if n > 0 {
			restA := ""
			if n < len(a) {
				restA = a[n:]
			}
			restB := (*b)[n:]
			return (*b)[:n] + kanbanMidpoint(restA, &restB)
		}
	}

	digitA := 0
	if a != "" {
		digitA = kanbanRankLookup[a[0]]
	}
	digitB := len(kanbanRankDigits)
	if b != nil {
		digitB = kanbanRankLookup[(*b)[0]]
	}
	if digitB-digitA > 1 {
		midDigit := (digitA + digitB + 1) / 2
		return string(kanbanRankDigits[midDigit])
	}
	if b != nil && len(*b) > 1 {
		return (*b)[:1]
	}
	restA := ""
	if len(a) > 0 {
		restA = a[1:]
	}
	return string(kanbanRankDigits[digitA]) + kanbanMidpoint(restA, nil)
}

func kanbanPrependChar(s string, c byte) string {
	return string(c) + s
}

func kanbanSliceFrom1(s string) string {
	if len(s) <= 1 {
		return ""
	}
	return s[1:]
}

// kanbanIncrementInteger returns the successor integer part, or ("", false) at the maximum.
func kanbanIncrementInteger(x string) (string, bool) {
	kanbanValidateInteger(x)
	head := x[0]
	trailing := ""
	for i := len(x) - 1; i >= 1; i-- {
		d := kanbanRankLookup[x[i]] + 1
		if d == len(kanbanRankDigits) {
			trailing = kanbanPrependChar(trailing, kanbanRankZero)
		} else {
			return string(head) + x[1:i] + string(kanbanRankDigits[d]) + trailing, true
		}
	}
	headIndex := kanbanIntLookup[head]
	if headIndex == len(kanbanIntDigits)-1 {
		return "", false
	}
	h := kanbanIntDigits[headIndex+1]
	lengthDelta := kanbanGetIntegerLength(h) - kanbanGetIntegerLength(head)
	switch {
	case lengthDelta > 0:
		return string(h) + trailing + string(kanbanRankZero), true
	case lengthDelta < 0:
		return string(h) + kanbanSliceFrom1(trailing), true
	default:
		return string(h) + trailing, true
	}
}

// kanbanDecrementInteger returns the predecessor integer part, or ("", false) at the minimum.
func kanbanDecrementInteger(x string) (string, bool) {
	kanbanValidateInteger(x)
	head := x[0]
	last := kanbanRankDigits[len(kanbanRankDigits)-1]
	trailing := ""
	for i := len(x) - 1; i >= 1; i-- {
		d := kanbanRankLookup[x[i]] - 1
		if d == -1 {
			trailing = kanbanPrependChar(trailing, last)
		} else {
			return string(head) + x[1:i] + string(kanbanRankDigits[d]) + trailing, true
		}
	}
	headIndex := kanbanIntLookup[head]
	if headIndex == 0 {
		return "", false
	}
	h := kanbanIntDigits[headIndex-1]
	lengthDelta := kanbanGetIntegerLength(h) - kanbanGetIntegerLength(head)
	switch {
	case lengthDelta > 0:
		return string(h) + trailing + string(last), true
	case lengthDelta < 0:
		return string(h) + kanbanSliceFrom1(trailing), true
	default:
		return string(h) + trailing, true
	}
}

// generateKeyBetween returns an ASCII key strictly between a and b under
// byte-wise (SQLite COLLATE BINARY) order; nil bounds are unbounded ends.
func generateKeyBetween(a, b *string) string {
	if a != nil {
		kanbanValidateOrderKey(*a)
	}
	if b != nil {
		kanbanValidateOrderKey(*b)
	}
	if a != nil && b != nil && *a > *b {
		a, b = b, a
	}

	if a == nil {
		if b == nil {
			head := kanbanIntDigits[len(kanbanIntDigits)/2]
			return string(head) + string(kanbanRankZero)
		}
		ib := kanbanGetIntegerPart(*b)
		fb := (*b)[len(ib):]
		if kanbanIsSmallestInteger(ib) {
			return ib + kanbanMidpoint("", &fb)
		}
		if ib < *b {
			return ib
		}
		res, ok := kanbanDecrementInteger(ib)
		if !ok {
			panic("state: cannot decrement order key integer any more")
		}
		return res
	}

	if b == nil {
		ia := kanbanGetIntegerPart(*a)
		fa := (*a)[len(ia):]
		i, ok := kanbanIncrementInteger(ia)
		if !ok {
			return ia + kanbanMidpoint(fa, nil)
		}
		return i
	}

	ia := kanbanGetIntegerPart(*a)
	fa := (*a)[len(ia):]
	ib := kanbanGetIntegerPart(*b)
	fb := (*b)[len(ib):]
	if ia == ib {
		return ia + kanbanMidpoint(fa, &fb)
	}
	i, ok := kanbanIncrementInteger(ia)
	if !ok {
		panic("state: cannot increment order key integer any more")
	}
	if i < *b {
		return i
	}
	return ia + kanbanMidpoint(fa, nil)
}
