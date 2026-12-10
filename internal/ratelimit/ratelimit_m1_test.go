package ratelimit

import (
	"strconv"
	"testing"
)

// TestM1_LimiterKeepsBoundedKeys is the gate for the key cap (M2 in the fix
// list): a flood of new addresses can't grow a Limiter's memory without
// bound, because past its cap the least recently used keys go.
func TestM1_LimiterKeepsBoundedKeys(t *testing.T) {
	l := New(1.0/3600, 1)
	if ok, _ := l.Allow("first"); !ok {
		t.Fatal("a new key should get its burst")
	}
	if ok, _ := l.Allow("first"); ok {
		t.Fatal("a burst of 1 should be spent after one request")
	}
	for i := 0; i < 150000; i++ {
		l.Allow("addr-" + strconv.Itoa(i))
	}
	if ok, _ := l.Allow("first"); !ok {
		t.Errorf("NOT BUILT (M1, M2): after 150000 other keys the limiter still holds the first, least recently used one; cap the keys it stores, dropping the least recently used, so a flood of addresses can't grow its memory without bound")
	}
}
