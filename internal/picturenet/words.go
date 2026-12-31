// SPDX-License-Identifier: AGPL-3.0-or-later

package picturenet

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/airencracken/comfylib/smallnet"
)

const (
	tokens     = 49408
	startToken = tokens - 2
	endToken   = tokens - 1
	mostTokens = 77
	wordDepth  = 3
	mergeCount = 48894
)

// Words turns words into meanings. It takes about 20 MiB beside the weights,
// which it goes on reading from, and may be used by several goroutines.
type Words struct {
	ids        map[string]int
	ranks      map[[2]string]int
	letters    [256]string
	table      smallnet.Table
	places     []float32
	blocks     [wordDepth]block
	after      layerNorm
	projection linear
}

// NewWords reads the weights of the word half and its list of merges: the
// pairs of letters or parts of words that belong together, one a line.
func NewWords(weights []byte, merges string) (*Words, error) {
	r := newReader(weights)
	w := &Words{}
	w.table = r.Table(tokens, width)
	w.places = r.values(mostTokens, width)
	for i := range w.blocks {
		w.blocks[i] = readBlock(r)
	}
	w.after = r.norm()
	w.projection = linear{weights: r.values(Size, width), in: width, out: Size}
	if err := r.finish("word"); err != nil {
		return nil, err
	}
	return w, w.readMerges(merges)
}

// Read returns what words say. Only about the first 75 short words count.
func (w *Words) Read(text string) (Meaning, error) {
	ids := w.split(text)
	if len(ids) == 2 {
		return nil, ErrNoResult // nothing but the marks around the words
	}
	x := make([]float32, len(ids)*width)
	for i, id := range ids {
		w.table.Row(id, x[i*width:][:width])
	}
	add(x, w.places[:len(x)])
	memory := newWorking(len(ids))
	for i := range w.blocks {
		w.blocks[i].run(x, memory, true)
	}
	last := x[len(x)-width:]
	w.after.run(last, last)
	out := make([]float32, Size)
	w.projection.run(last, out)
	return newMeaning(out)
}

// Knows reports whether text is made of words the net has a part of its own
// for, as it has for almost every common English word. It spells others out,
// and what it makes of those is mostly chance. Numbers and one letter over and
// over have parts too, but name nothing.
func (w *Words) Knows(text string) bool {
	if len(text) > maxText || strings.ContainsFunc(text, unicode.IsNumber) {
		return false
	}
	named := false
	for _, word := range wordPattern.FindAllString(strings.ToLower(strings.ToValidUTF8(text, "")), -1) {
		if len(w.merge(word)) != 1 {
			return false
		}
		first, size := utf8.DecodeRuneInString(word)
		if unicode.IsLetter(first) && strings.Trim(word[size:], string(first)) != "" {
			named = true
		}
	}
	return named
}

// wordEnd marks a part that ends a word.
const wordEnd = "</w>"

func (w *Words) readMerges(merges string) error {
	// Each of the 256 bytes is written as a letter of its own. The printable
	// ones stand for themselves and come first.
	w.ids = make(map[string]int, tokens)
	w.ranks = make(map[[2]string]int, mergeCount)
	printable := func(b int) bool { return b >= '!' && b <= '~' || b >= 0xa1 && b <= 0xac || b >= 0xae }
	next, order := 0, make([]string, 0, 256)
	for b := range 256 {
		if printable(b) {
			w.letters[b] = string(rune(b))
			order = append(order, w.letters[b])
		}
	}
	for b := range 256 {
		if !printable(b) {
			w.letters[b] = string(rune(256 + next))
			order = append(order, w.letters[b])
			next++
		}
	}
	for i, letter := range order {
		w.ids[letter], w.ids[letter+wordEnd] = i, 256+i
	}
	for line := range strings.Lines(merges) {
		first, second, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !ok || first == "" || second == "" {
			return ErrWeights
		}
		rank := len(w.ranks)
		w.ranks[[2]string{first, second}] = rank
		w.ids[first+second] = 512 + rank
	}
	if len(w.ranks) != mergeCount {
		return ErrWeights
	}
	return nil
}

var wordPattern = regexp.MustCompile(`'s|'t|'re|'ve|'m|'ll|'d|\p{L}+|\p{N}|[^\s\p{L}\p{N}]+`)

// maxText bounds the text looked at. More could not count anyway.
const maxText = 2000

// split turns text into the numbers of its parts, between a start and an end.
func (w *Words) split(text string) []int {
	if len(text) > maxText {
		text = text[:maxText]
	}
	text = strings.ToLower(strings.Join(strings.Fields(strings.ToValidUTF8(text, "")), " "))
	ids := []int{startToken}
	for _, word := range wordPattern.FindAllString(text, -1) {
		ids = append(ids, w.merge(word)...)
		if len(ids) >= mostTokens {
			ids = ids[:mostTokens-1]
			break
		}
	}
	return append(ids, endToken)
}

// merge joins the letters of a word into the parts the net knows, the pair
// listed first before others.
func (w *Words) merge(word string) []int {
	parts := make([]string, len(word))
	for i := range len(word) {
		parts[i] = w.letters[word[i]]
	}
	parts[len(parts)-1] += wordEnd
	for {
		best, at := mergeCount, -1
		for i := range len(parts) - 1 {
			if rank, ok := w.ranks[[2]string{parts[i], parts[i+1]}]; ok && rank < best {
				best, at = rank, i
			}
		}
		if at < 0 {
			break
		}
		first, second := parts[at], parts[at+1]
		joined := parts[:0]
		for i := 0; i < len(parts); i++ {
			if i+1 < len(parts) && parts[i] == first && parts[i+1] == second {
				joined = append(joined, first+second)
				i++
			} else {
				joined = append(joined, parts[i])
			}
		}
		parts = joined
	}
	ids := make([]int, len(parts))
	for i, part := range parts {
		ids[i] = w.ids[part]
	}
	return ids
}
