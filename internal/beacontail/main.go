// Beacontail measures how far an adversary can steer the draw a bond's challenge comes from. Run it with
//
//	go run ./internal/beacontail ADVERSARY_SEATS ADVERSARY_SHARE HONEST_SEATS DRAWS BEAM
//
// for example 1 0.333 128 5000 16. It models the rule in core/chain/beacon.go, not the node.
//
// Effective option count of the init-challenge beacon's draw under the weighted round-0 designee,
// with withholding manipulation (the adversary's decision problem, after Alpturer–Weinberg's
// treatment of RANDAO tail manipulation).
//
// Each height's round-0 designee is chosen by weight from H(R‖h). An honest designee reveals its
// onion preimage (unknown to the adversary until revealed). An adversarial one reveals (R moves) or
// withholds (R stays, the height passes). The draw closes when the distinct revealers' weight
// exceeds 1/3 of the total; the challenge comes from R at close.
//
// With p = the chance that one challenge favours the adversary's partial plot (tiny), its best
// success chance per draw is V ≈ p·S, where from any state:
//
//	S(state) = |K| + max over f in F of S(after f's honest reveal)
//
// K = closings reachable through adversarial designees only (known now: the adversary can evaluate
// each), F = the first honest designee heights along those paths (re-rolls it cannot evaluate yet;
// an honest reveal that closes the draw counts 1). a = log2 S. The max over F is taken by a beam of
// width B over the chain of re-rolls; B is raised until the tail stops moving.
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
)

type seat struct {
	adv bool
	w   float64
}

var (
	seats []seat
	cum   []float64
	total float64
)

func designee(r [32]byte, h uint64) int {
	var b [40]byte
	copy(b[:32], r[:])
	binary.BigEndian.PutUint64(b[32:], h)
	s := sha256.Sum256(b[:])
	x := float64(binary.BigEndian.Uint64(s[:8])) / math.Pow(2, 64) * total
	i := sort.SearchFloat64s(cum, x)
	if i < len(cum) && cum[i] == x {
		i++
	}
	if i >= len(seats) {
		i = len(seats) - 1
	}
	return i
}

func mix(r [32]byte, d int, h uint64) [32]byte {
	var b [48]byte
	copy(b[:32], r[:])
	binary.BigEndian.PutUint64(b[32:], uint64(d))
	binary.BigEndian.PutUint64(b[40:], h)
	return sha256.Sum256(b[:])
}

type state struct {
	r   [32]byte
	h   uint64
	rev []bool
	w   float64
}

func (s state) revealBy(d int) (state, bool) {
	rev, w := s.rev, s.w
	if !rev[d] {
		rev = append([]bool(nil), s.rev...)
		rev[d] = true
		w += seats[d].w
	}
	return state{mix(s.r, d, s.h), s.h + 1, rev, w}, 3*w > total
}

const kCap = 1 << 20

// expand returns |K| and the states after each frontier honest reveal (closed=true: that reveal closes).
func expand(s0 state) (int, []state, int) {
	k, honestClosings := 0, 0
	var front []state
	stack := []state{s0}
	for len(stack) > 0 && k < kCap {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		d := designee(s.r, s.h)
		if !seats[d].adv {
			nx, closed := s.revealBy(d)
			if closed {
				honestClosings++
			} else {
				front = append(front, nx)
			}
			continue
		}
		stack = append(stack, state{s.r, s.h + 1, s.rev, s.w})
		if nx, closed := s.revealBy(d); closed {
			k++
		} else {
			stack = append(stack, nx)
		}
	}
	return k, front, honestClosings
}

type cand struct {
	acc int
	s   state
}

func score(s0 state, beam int) int {
	best := 0
	cur := []cand{{0, s0}}
	for len(cur) > 0 {
		var next []cand
		for _, c := range cur {
			k, front, hc := expand(c.s)
			acc := c.acc + k
			if hc > 0 && acc+1 > best { // an honest closing is one fresh re-roll
				best = acc + 1
			}
			if acc > best {
				best = acc
			}
			for _, f := range front {
				next = append(next, cand{acc, f})
			}
		}
		// keep the B most promising by accumulated known options, then revealed weight
		sort.Slice(next, func(i, j int) bool {
			if next[i].acc != next[j].acc {
				return next[i].acc > next[j].acc
			}
			return next[i].s.w > next[j].s.w
		})
		if len(next) > beam {
			next = next[:beam]
		}
		cur = next
	}
	return best
}

func main() {
	if len(os.Args) != 6 {
		fmt.Fprintln(os.Stderr, "usage: beacontail ADVERSARY_SEATS ADVERSARY_SHARE HONEST_SEATS DRAWS BEAM")
		os.Exit(2)
	}
	advSeats, _ := strconv.Atoi(os.Args[1])
	alpha, _ := strconv.ParseFloat(os.Args[2], 64)
	nH, _ := strconv.Atoi(os.Args[3])
	samples, _ := strconv.Atoi(os.Args[4])
	beam, _ := strconv.Atoi(os.Args[5])
	for i := 0; i < advSeats; i++ {
		seats = append(seats, seat{true, alpha / float64(advSeats)})
	}
	for i := 0; i < nH; i++ {
		seats = append(seats, seat{false, (1 - alpha) / float64(nH)})
	}
	acc := 0.0
	for _, s := range seats {
		acc += s.w
		cum = append(cum, acc)
	}
	total = acc
	var as []float64
	sum := 0.0
	for i := 0; i < samples; i++ {
		var r [32]byte
		binary.BigEndian.PutUint64(r[:], uint64(i)+7)
		r = sha256.Sum256(r[:])
		s := score(state{r, uint64(i) * 7919, make([]bool, len(seats)), 0}, beam)
		sum += float64(s)
		as = append(as, math.Log2(math.Max(1, float64(s))))
	}
	sort.Float64s(as)
	q := func(p float64) float64 { return as[int(p*float64(len(as)-1))] }
	fmt.Printf("alpha=%.2f advSeats=%d honest=%d beam=%d n=%d: a(mean S)=%.1f median=%.1f p99=%.1f p99.9=%.1f max=%.1f\n",
		alpha, advSeats, nH, beam, samples, math.Log2(sum/float64(samples)), q(0.5), q(0.99), q(0.999), as[len(as)-1])
}
