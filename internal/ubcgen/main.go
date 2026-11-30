// Command ubcgen generates the unavoidable bit condition (UBC) checks of
// package ubc.
//
// Every check has the shape "bit a of W[i] XOR bit b of W[j] must equal c, or
// the DVs in a set are ruled out". For one DV the published conditions are a
// basis of a linear space rather than a fixed list: any set of relations that
// spans the same space yields the same mask. ubcgen exploits that freedom to
// pick relations that suit each target.
//
// Each target gets a prefix, which runs on every block, and a tail, which
// runs only for the DVs the prefix leaves standing and completes their basis.
// The prefix of a vector target is made of groups. A group covers relations
// of one shape (the same word gap and the same shift between the two bits) at
// consecutive words, so that one pair of vector loads tests all of its lanes.
//
// The approach follows the sha1dc Rust crate by Sam Reis
// (https://github.com/srijs/sha1dc, MIT or Apache-2.0).
//
// Run it from package ubc with go generate.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/format"
	"log"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"sort"
)

const (
	words = 80
	dvs   = 32
)

// node names bit b of W[w] as w*32 + b.
type node uint16

func mkNode(w, b int) node { return node(w*32 + b) }
func (n node) word() int   { return int(n) / 32 }
func (n node) bit() int    { return int(n) % 32 }

// uf is a union-find over nodes that tracks the parity between each node and
// its root, which is the XOR of the bits along the path.
type uf struct {
	parent map[node]node
	parity map[node]uint8
	rank   int
}

func newUF() *uf { return &uf{parent: map[node]node{}, parity: map[node]uint8{}} }

func (u *uf) find(n node) (node, uint8) {
	p, ok := u.parent[n]
	if !ok {
		return n, 0
	}
	if p == n {
		return n, 0
	}
	root, par := u.find(p)
	par ^= u.parity[n]
	u.parent[n] = root
	u.parity[n] = par
	return root, par
}

// union records that x XOR y equals c. It reports whether that added to the
// span, which is false when the relation was already implied.
func (u *uf) union(x, y node, c uint8) bool {
	rx, px := u.find(x)
	ry, py := u.find(y)
	if rx == ry {
		return false
	}
	if _, ok := u.parent[rx]; !ok {
		u.parent[rx], u.parity[rx] = rx, 0
	}
	if _, ok := u.parent[ry]; !ok {
		u.parent[ry], u.parity[ry] = ry, 0
	}
	u.parent[rx] = ry
	u.parity[rx] = px ^ py ^ c
	u.rank++
	return true
}

func (u *uf) connected(x, y node) bool {
	rx, _ := u.find(x)
	ry, _ := u.find(y)
	return rx == ry
}

// rel is a relation x XOR y = c, with x before y, that holds for every DV in
// dvs whenever an attack along it is in progress.
type rel struct {
	x, y node
	c    uint8
	dvs  uint32
}

// shape is what the lanes of a vector group share.
type shape struct {
	gap   int // word distance from x to y
	shift int // bit of y minus bit of x
}

func (r rel) shape() shape {
	return shape{gap: r.y.word() - r.x.word(), shift: r.y.bit() - r.x.bit()}
}

// model holds the full span of each DV and every relation in it.
type model struct {
	full  [dvs]*uf
	rels  []rel
	byKey map[shape]map[int][]rel // shape, then the word of x
}

func newModel() *model {
	m := &model{byKey: map[shape]map[int][]rel{}}
	members := [dvs][]node{}
	for d := 0; d < dvs; d++ {
		m.full[d] = newUF()
		seen := map[node]bool{}
		for _, c := range conds {
			if c.dvs&(1<<d) == 0 {
				continue
			}
			x, y := mkNode(int(c.i), int(c.a)), mkNode(int(c.j), int(c.b))
			m.full[d].union(x, y, c.c)
			for _, n := range []node{x, y} {
				if !seen[n] {
					seen[n] = true
					members[d] = append(members[d], n)
				}
			}
		}
		sort.Slice(members[d], func(i, j int) bool { return members[d][i] < members[d][j] })
	}

	type key struct {
		x, y node
		c    uint8
	}
	acc := map[key]uint32{}
	for d := 0; d < dvs; d++ {
		ns := members[d]
		for i := range ns {
			for j := i + 1; j < len(ns); j++ {
				ri, pi := m.full[d].find(ns[i])
				rj, pj := m.full[d].find(ns[j])
				if ri != rj {
					continue
				}
				acc[key{ns[i], ns[j], pi ^ pj}] |= 1 << d
			}
		}
	}
	for k, v := range acc {
		m.rels = append(m.rels, rel{x: k.x, y: k.y, c: k.c, dvs: v})
	}
	sort.Slice(m.rels, func(i, j int) bool {
		a, b := m.rels[i], m.rels[j]
		if a.x != b.x {
			return a.x < b.x
		}
		if a.y != b.y {
			return a.y < b.y
		}
		return a.c < b.c
	})
	for _, r := range m.rels {
		s := r.shape()
		if m.byKey[s] == nil {
			m.byKey[s] = map[int][]rel{}
		}
		m.byKey[s][r.x.word()] = append(m.byKey[s][r.x.word()], r)
	}
	return m
}

// state is the span the prefix chosen so far covers, per DV.
type state struct {
	sel [dvs]*uf
}

func newState() *state {
	s := &state{}
	for d := range s.sel {
		s.sel[d] = newUF()
	}
	return s
}

func (s *state) add(r rel) {
	for v := r.dvs; v != 0; v &= v - 1 {
		d := bits.TrailingZeros32(v)
		s.sel[d].union(r.x, r.y, r.c)
	}
}

// survivors is the expected number of DVs a random block leaves standing.
func (s *state) survivors() float64 {
	t := 0.0
	for d := range s.sel {
		t += math.Ldexp(1, -s.sel[d].rank)
	}
	return t
}

// group is one vector operation of the prefix. Lane k tests the relation in
// lanes[k], or nothing when its dvs are zero.
type group struct {
	shape shape
	start int // the word of x in lane 0
	lanes []rel
}

// plan is a target's prefix and tail.
type plan struct {
	name   string
	width  int
	groups []group
	tail   [dvs][]rel
	surv   float64
	checks float64 // expected tail checks per block
}

// solve picks budget groups of width lanes greedily, each time the group that
// lowers survivors the most.
func solve(m *model, name string, width, budget int) plan {
	s := newState()
	p := plan{name: name, width: width}

	shapes := make([]shape, 0, len(m.byKey))
	for k := range m.byKey {
		shapes = append(shapes, k)
	}
	sort.Slice(shapes, func(i, j int) bool {
		if shapes[i].gap != shapes[j].gap {
			return shapes[i].gap < shapes[j].gap
		}
		return shapes[i].shift < shapes[j].shift
	})

	for n := 0; n < budget; n++ {
		var best group
		bestGain := 0.0
		for _, sh := range shapes {
			byWord := m.byKey[sh]
			lo, hi := words, 0
			for w := range byWord {
				lo, hi = min(lo, w), max(hi, w)
			}
			for start := max(0, lo-width+1); start <= hi; start++ {
				if start+sh.gap+width > words || start+width > words {
					break
				}
				g, gain := fill(s, byWord, sh, start, width)
				if gain > bestGain+1e-12 {
					best, bestGain = g, gain
				}
			}
		}
		if bestGain == 0 {
			break
		}
		for _, r := range best.lanes {
			if r.dvs != 0 {
				s.add(r)
			}
		}
		p.groups = append(p.groups, best)
	}

	p.surv = s.survivors()
	for d := 0; d < dvs; d++ {
		// Complete the prefix's span of d with d's own conditions.
		sel := s.sel[d]
		for _, c := range conds {
			if c.dvs&(1<<d) == 0 {
				continue
			}
			x, y := mkNode(int(c.i), int(c.a)), mkNode(int(c.j), int(c.b))
			if sel.union(x, y, c.c) {
				p.tail[d] = append(p.tail[d], rel{x: x, y: y, c: c.c, dvs: 1 << d})
			}
		}
		if sel.rank != m.full[d].rank {
			log.Fatalf("%s: DV %d spans rank %d, want %d", name, d, sel.rank, m.full[d].rank)
		}
		// A DV reaches the tail with probability 2^-rank and then runs
		// checks until one fails, which each does with probability 1/2.
		pre := sel.rank - len(p.tail[d])
		exp := 0.0
		for k := 1; k <= len(p.tail[d]); k++ {
			exp += math.Ldexp(1, -(k - 1))
		}
		p.checks += math.Ldexp(1, -pre) * exp
	}
	return p
}

// fill picks, lane by lane, the relation that adds the most given the lanes
// before it.
func fill(s *state, byWord map[int][]rel, sh shape, start, width int) (group, float64) {
	g := group{shape: sh, start: start, lanes: make([]rel, width)}
	total := 0.0
	var picked []rel
	for k := 0; k < width; k++ {
		var best rel
		bestGain := 0.0
		for _, r := range byWord[start+k] {
			gn := gainWith(s, picked, r)
			if gn > bestGain+1e-12 {
				best, bestGain = r, gn
			}
		}
		if bestGain > 0 {
			g.lanes[k] = best
			picked = append(picked, best)
			total += bestGain
		}
	}
	return g, total
}

// gainWith is the gain of r once the relations in picked are in the span.
func gainWith(s *state, picked []rel, r rel) float64 {
	g := 0.0
	for v := r.dvs; v != 0; v &= v - 1 {
		d := bits.TrailingZeros32(v)
		sel := s.sel[d]
		rank := sel.rank
		var tmp *uf
		for _, p := range picked {
			if p.dvs&(1<<d) == 0 {
				continue
			}
			if tmp == nil {
				tmp = clone(sel)
			}
			tmp.union(p.x, p.y, p.c)
		}
		if tmp != nil {
			sel = tmp
			rank = tmp.rank
		}
		if !sel.connected(r.x, r.y) {
			g += math.Ldexp(1, -(rank + 1))
		}
	}
	return g
}

func clone(u *uf) *uf {
	c := &uf{parent: make(map[node]node, len(u.parent)), parity: make(map[node]uint8, len(u.parity)), rank: u.rank}
	for k, v := range u.parent {
		c.parent[k] = v
	}
	for k, v := range u.parity {
		c.parity[k] = v
	}
	return c
}

func main() {
	out := flag.String("out", ".", "directory to write the generated files into")
	report := flag.Bool("report", false, "print plan costs for a range of budgets and exit")
	scalarN := flag.Int("scalar", scalarBudget, "groups in the scalar prefix")
	avx2N := flag.Int("avx2", avx2Budget, "groups in the AVX2 prefix")
	neonN := flag.Int("neon", neonBudget, "groups in the NEON prefix")
	flag.Parse()

	m := newModel()
	if *report {
		for _, t := range []struct {
			name  string
			width int
		}{{"scalar", 1}, {"avx2", 8}, {"neon", 4}} {
			for _, b := range []int{0, 4, 8, 10, 12, 16, 20, 24, 32, 48, 64} {
				p := solve(m, t.name, t.width, b)
				fmt.Printf("%-7s budget %3d: groups %3d survivors %8.4f tail checks %7.4f\n",
					t.name, b, len(p.groups), p.surv, p.checks)
			}
		}
		return
	}

	scalar := solve(m, "Scalar", 1, *scalarN)
	avx2 := solve(m, "AVX2", 8, *avx2N)
	neon := solve(m, "NEON", 4, *neonN)
	for _, p := range []plan{scalar, avx2, neon} {
		log.Printf("%s: %d groups, survivors %.4f, tail checks %.4f", p.name, len(p.groups), p.surv, p.checks)
	}

	write(filepath.Join(*out, "ubc_generated.go"), emitGo(scalar, avx2, neon), true)
	write(filepath.Join(*out, "conds_generated_test.go"), emitConds(), true)
	write(filepath.Join(*out, "dvmask_avx2_amd64.s"), emitAVX2(avx2), false)
	write(filepath.Join(*out, "dvmask_neon_arm64.s"), emitNEON(neon), false)
}

// The budgets are the ones that hashed fastest. The scalar and AVX2 ones were
// measured on Zen 5, and AVX2 again on Zen 4. The NEON one was swept from 6 to
// 32 on a Neoverse runner, where 12 and 14 tied and 14 was ahead on 1 KiB and
// 8 KiB inputs.
const (
	scalarBudget = 32
	avx2Budget   = 10
	neonBudget   = 14
)

func write(path string, src []byte, gofmt bool) {
	if gofmt {
		var err error
		src, err = format.Source(src)
		if err != nil {
			log.Fatalf("formatting %s: %v", path, err)
		}
	}
	if err := os.WriteFile(path, src, 0o644); err != nil {
		log.Fatal(err)
	}
}

const header = "// Code generated by internal/ubcgen. DO NOT EDIT.\n\n"

func emitGo(scalar plan, vec ...plan) []byte {
	var b bytes.Buffer
	b.WriteString(header)
	b.WriteString("package ubc\n\n")

	fmt.Fprintf(&b, "// prefixScalar runs the scalar prefix, which leaves %.4f DVs standing on\n", scalar.surv)
	b.WriteString("// average for a random block.\n")
	b.WriteString("func prefixScalar(W *[80]uint32) uint32 {\n\tmask := ^uint32(0)\n")
	for _, g := range scalar.groups {
		r := g.lanes[0]
		fmt.Fprintf(&b, "\tmask &= ((W[%d]>>%d^W[%d]>>%d^%d)&1 - 1) | 0x%08x\n",
			r.x.word(), r.x.bit(), r.y.word(), r.y.bit(), r.c, ^r.dvs)
	}
	b.WriteString("\treturn mask\n}\n\n")

	for _, p := range append([]plan{scalar}, vec...) {
		emitTail(&b, p)
	}
	return b.Bytes()
}

// emitConds writes the conditions the generator starts from, which the tests
// use to build blocks that keep a DV standing.
func emitConds() []byte {
	var b bytes.Buffer
	b.WriteString(header)
	b.WriteString("package ubc\n\n")
	b.WriteString("// conds are the unavoidable bit conditions as published: bit a of W[i] XOR\n")
	b.WriteString("// bit b of W[j] equals c whenever an attack along a DV in dvs is in progress.\n")
	b.WriteString("var conds = [...]struct {\n\ti, a, j, b, c uint8\n\tdvs           uint32\n}{\n")
	for _, c := range conds {
		fmt.Fprintf(&b, "\t{%d, %d, %d, %d, %d, 0x%08x},\n", c.i, c.a, c.j, c.b, c.c, c.dvs)
	}
	b.WriteString("}\n")
	return b.Bytes()
}

func emitTail(b *bytes.Buffer, p plan) {
	var checks []rel
	var spans [dvs][2]int
	for d := 0; d < dvs; d++ {
		spans[d] = [2]int{len(checks), len(p.tail[d])}
		checks = append(checks, p.tail[d]...)
	}
	fmt.Fprintf(b, "// tailChecks%s completes, per DV, the span the %s prefix covers.\n", p.name, p.name)
	fmt.Fprintf(b, "var tailChecks%s = [...]tailCheck{\n", p.name)
	for _, r := range checks {
		fmt.Fprintf(b, "\t{%d, %d, %d, %d, %d},\n", r.x.word(), r.x.bit(), r.y.word(), r.y.bit(), r.c)
	}
	b.WriteString("}\n\n")
	fmt.Fprintf(b, "// tailSpans%s locates each DV's checks in tailChecks%s.\n", p.name, p.name)
	fmt.Fprintf(b, "var tailSpans%s = [32]tailSpan{\n", p.name)
	for d := 0; d < dvs; d++ {
		fmt.Fprintf(b, "\t{%d, %d},\n", spans[d][0], spans[d][1])
	}
	b.WriteString("}\n\n")
}

// groupConsts lays out a group's per-lane constants: the test bit, the
// expected value of that bit, and the DVs a failing lane rules out.
func groupConsts(g group) (test, want, dvsOut []uint32) {
	n := len(g.lanes)
	test, want, dvsOut = make([]uint32, n), make([]uint32, n), make([]uint32, n)
	for k, r := range g.lanes {
		if r.dvs == 0 {
			continue
		}
		// The bit of x lines up with the bit of y once the other word
		// is shifted, and the result is read at the lower of the two.
		tb := r.x.bit()
		if g.shape.shift < 0 {
			tb = r.y.bit()
		}
		test[k] = 1 << tb
		want[k] = uint32(r.c) << tb
		dvsOut[k] = r.dvs
	}
	return
}

func emitData(b *bytes.Buffer, sym string, groups []group) {
	off := 0
	for _, g := range groups {
		test, want, d := groupConsts(g)
		for _, vs := range [][]uint32{test, want, d} {
			for _, v := range vs {
				fmt.Fprintf(b, "DATA %s<>+%d(SB)/4, $0x%08x\n", sym, off, v)
				off += 4
			}
		}
	}
	fmt.Fprintf(b, "GLOBL %s<>(SB), RODATA|NOPTR, $%d\n\n", sym, max(off, 4))
}

// emitLoads writes the instructions that leave, in lanes of reg0, bit tb of
// W[x] XOR the bit of W[y] it is tested against.
func emitLoads(b *bytes.Buffer, g group, mov, reg0, reg1, shr, xor string) {
	x, y := 4*g.start, 4*(g.start+g.shape.gap)
	fmt.Fprintf(b, "\t%s %d(AX), %s\n", mov, x, reg0)
	if g.shape.gap == 0 {
		fmt.Fprintf(b, "\t%s $%d, %s, %s\n", shr, abs(g.shape.shift), reg0, reg1)
	} else {
		fmt.Fprintf(b, "\t%s %d(AX), %s\n", mov, y, reg1)
		switch {
		case g.shape.shift > 0:
			fmt.Fprintf(b, "\t%s $%d, %s, %s\n", shr, g.shape.shift, reg1, reg1)
		case g.shape.shift < 0:
			fmt.Fprintf(b, "\t%s $%d, %s, %s\n", shr, -g.shape.shift, reg0, reg0)
		}
	}
	fmt.Fprintf(b, "\t%s %s, %s, %s\n", xor, reg1, reg0, reg0)
}

func allZero(vs []uint32) bool {
	for _, v := range vs {
		if v != 0 {
			return false
		}
	}
	return true
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func emitAVX2(p plan) []byte {
	var b bytes.Buffer
	b.WriteString(header)
	b.WriteString("//go:build !noasm && gc && amd64\n\n#include \"textflag.h\"\n\n")
	emitData(&b, "avx2Groups", p.groups)
	fmt.Fprintf(&b, "// func prefixAVX2(W *[80]uint32) uint32\n")
	fmt.Fprintf(&b, "// Requires: AVX, AVX2\n//\n")
	fmt.Fprintf(&b, "// Runs %d groups of 8 lanes, which leave %.4f DVs standing on average.\n", len(p.groups), p.surv)
	b.WriteString("TEXT ·prefixAVX2(SB), NOSPLIT, $0-12\n")
	b.WriteString("\tMOVQ W+0(FP), AX\n")
	accs := []string{"Y8", "Y9", "Y10"}
	for _, a := range append(accs, "Y15") {
		fmt.Fprintf(&b, "\tVPXOR %s, %s, %s\n", a, a, a)
	}
	for n, g := range p.groups {
		r0, r1 := fmt.Sprintf("Y%d", (2*n)%8), fmt.Sprintf("Y%d", (2*n+1)%8)
		base := n * 96
		fmt.Fprintf(&b, "\n\t// group %d: W[%d+k] vs W[%d+k] >> %d\n", n, g.start, g.start+g.shape.gap, g.shape.shift)
		emitLoads(&b, g, "VMOVDQU", r0, r1, "VPSRLD", "VPXOR")
		fmt.Fprintf(&b, "\tVPAND avx2Groups<>+%d(SB), %s, %s\n", base, r0, r0)
		if _, want, _ := groupConsts(g); allZero(want) {
			// Every lane expects a zero, which Y15 holds.
			fmt.Fprintf(&b, "\tVPCMPEQD Y15, %s, %s\n", r0, r0)
		} else {
			fmt.Fprintf(&b, "\tVPCMPEQD avx2Groups<>+%d(SB), %s, %s\n", base+32, r0, r0)
		}
		fmt.Fprintf(&b, "\tVPANDN avx2Groups<>+%d(SB), %s, %s\n", base+64, r0, r0)
		acc := accs[n%len(accs)]
		fmt.Fprintf(&b, "\tVPOR %s, %s, %s\n", r0, acc, acc)
	}
	b.WriteString(`
	// OR the accumulators and their lanes together, and the DVs that are
	// left are the ones no lane ruled out.
	VPOR Y9, Y8, Y8
	VPOR Y10, Y8, Y8
	VEXTRACTI128 $1, Y8, X1
	VPOR X1, X8, X8
	VPSHUFD $0x4e, X8, X1
	VPOR X1, X8, X8
	VPSHUFD $0xb1, X8, X1
	VPOR X1, X8, X8
	VMOVD X8, AX
	NOTL AX
	VZEROUPPER
	MOVL AX, ret+8(FP)
	RET
`)
	return b.Bytes()
}

// emitNEON writes the NEON prefix. A lane fails when the bit it tests,
// XORed with the bit it expects, is set, which VCMTST turns into a full lane.
// Go's assembler has no VBIC, so the DVs of failing lanes are ORed in and the
// mask is inverted at the end, as in the AVX2 form.
func emitNEON(p plan) []byte {
	var b bytes.Buffer
	b.WriteString(header)
	b.WriteString("//go:build !noasm && gc && arm64\n\n#include \"textflag.h\"\n\n")
	emitData(&b, "neonGroups", p.groups)
	fmt.Fprintf(&b, "// func prefixNEON(W *[80]uint32) uint32\n//\n")
	fmt.Fprintf(&b, "// Runs %d groups of 4 lanes, which leave %.4f DVs standing on average.\n", len(p.groups), p.surv)
	b.WriteString("TEXT ·prefixNEON(SB), NOSPLIT, $0-12\n")
	b.WriteString("\tMOVD W+0(FP), R0\n")
	b.WriteString("\tMOVD $neonGroups<>(SB), R2\n")
	accs := []string{"V8", "V9", "V10"}
	for _, a := range accs {
		fmt.Fprintf(&b, "\tVEOR %s.B16, %s.B16, %s.B16\n", a, a, a)
	}
	for n, g := range p.groups {
		_, want, _ := groupConsts(g)
		x, y := 4*g.start, 4*(g.start+g.shape.gap)
		fmt.Fprintf(&b, "\n\t// group %d: W[%d+k] vs W[%d+k] >> %d\n", n, g.start, g.start+g.shape.gap, g.shape.shift)
		fmt.Fprintf(&b, "\tVLD1.P 48(R2), [V2.S4, V3.S4, V4.S4]\n")
		fmt.Fprintf(&b, "\tADD $%d, R0, R3\n", x)
		fmt.Fprintf(&b, "\tVLD1 (R3), [V0.S4]\n")
		if g.shape.gap == 0 {
			fmt.Fprintf(&b, "\tVUSHR $%d, V0.S4, V1.S4\n", abs(g.shape.shift))
		} else {
			fmt.Fprintf(&b, "\tADD $%d, R0, R3\n", y)
			fmt.Fprintf(&b, "\tVLD1 (R3), [V1.S4]\n")
			switch {
			case g.shape.shift > 0:
				fmt.Fprintf(&b, "\tVUSHR $%d, V1.S4, V1.S4\n", g.shape.shift)
			case g.shape.shift < 0:
				fmt.Fprintf(&b, "\tVUSHR $%d, V0.S4, V0.S4\n", -g.shape.shift)
			}
		}
		b.WriteString("\tVEOR V1.B16, V0.B16, V0.B16\n")
		if !allZero(want) {
			b.WriteString("\tVEOR V3.B16, V0.B16, V0.B16\n")
		}
		b.WriteString("\tVCMTST V2.S4, V0.S4, V0.S4\n")
		b.WriteString("\tVAND V4.B16, V0.B16, V0.B16\n")
		acc := accs[n%len(accs)]
		fmt.Fprintf(&b, "\tVORR V0.B16, %s.B16, %s.B16\n", acc, acc)
	}
	b.WriteString(`
	// OR the accumulators and their lanes together, and the DVs that are
	// left are the ones no lane ruled out.
	VORR V9.B16, V8.B16, V8.B16
	VORR V10.B16, V8.B16, V8.B16
	VMOV V8.D[0], R4
	VMOV V8.D[1], R5
	ORR R5, R4, R4
	LSR $32, R4, R5
	ORRW R5, R4, R4
	MVNW R4, R4
	MOVW R4, ret+8(FP)
	RET
`)
	return b.Bytes()
}
