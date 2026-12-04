// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package bre

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

type byteTokenCodec struct {
	tokens  [256]string
	reverse map[string]byte
}

const (
	byteTokenWordPrefixes = "ABCDEFGHIJKLMNOP"
	byteTokenWordSuffixes = "QRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_"
)

func newByteTokenCodec(wordBytes [256]bool) (byteTokenCodec, error) {
	if wordBytes['\n'] {
		return byteTokenCodec{}, fmt.Errorf("newline cannot be classified as a word byte")
	}
	c := byteTokenCodec{reverse: make(map[string]byte, 256)}
	wordPrefixes := []rune(byteTokenWordPrefixes)
	wordSuffixes := []rune(byteTokenWordSuffixes)
	for i := 0; i < 256; i++ {
		if byte(i) == '\n' {

			c.tokens[i] = "\n"
			continue
		}
		var token string
		if wordBytes[byte(i)] {
			token = string([]rune{
				wordPrefixes[i/len(wordSuffixes)],
				wordSuffixes[i%len(wordSuffixes)],
			})
		} else {

			token = string([]rune{rune(0xE000 + i/16), rune(0xE100 + i%16)})
		}
		c.tokens[i] = token
		c.reverse[token] = byte(i)
	}
	return c, nil
}

type encodedByteSubject struct {
	text         string
	rawToEncoded []int
	encodedToRaw map[int]int
}

func (c byteTokenCodec) encodeSubject(raw []byte) encodedByteSubject {
	var b strings.Builder

	b.Grow(len(raw) * 6)
	rawToEncoded := make([]int, len(raw)+1)
	encodedToRaw := make(map[int]int, len(raw)+1)
	for i, value := range raw {
		rawToEncoded[i] = b.Len()
		encodedToRaw[b.Len()] = i
		if value == '\n' {
			b.WriteByte('\n')
		} else {
			b.WriteString(c.tokens[value])
		}
	}
	rawToEncoded[len(raw)] = b.Len()
	encodedToRaw[b.Len()] = len(raw)
	return encodedByteSubject{
		text:         b.String(),
		rawToEncoded: rawToEncoded,
		encodedToRaw: encodedToRaw,
	}
}

func (s encodedByteSubject) encodedOffset(rawOffset int) (int, error) {
	if rawOffset < 0 || rawOffset >= len(s.rawToEncoded) {
		return 0, fmt.Errorf("raw byte offset %d is outside [0,%d]", rawOffset, len(s.rawToEncoded)-1)
	}
	return s.rawToEncoded[rawOffset], nil
}

func (s encodedByteSubject) rawOffset(encodedOffset int) (int, error) {
	if rawOffset, ok := s.encodedToRaw[encodedOffset]; ok {
		return rawOffset, nil
	}
	return 0, fmt.Errorf("encoded byte offset %d is not a source boundary", encodedOffset)
}

func (c byteTokenCodec) decodeSubject(encoded string) ([]byte, error) {
	decoded := make([]byte, 0, len(encoded))
	for len(encoded) > 0 {
		if encoded[0] == '\n' {
			decoded = append(decoded, '\n')
			encoded = encoded[1:]
			continue
		}
		first, firstSize := utf8.DecodeRuneInString(encoded)
		if first == utf8.RuneError && firstSize == 1 {
			return nil, fmt.Errorf("invalid UTF-8 in byte token")
		}
		if firstSize >= len(encoded) {
			return nil, fmt.Errorf("incomplete byte token")
		}
		second, secondSize := utf8.DecodeRuneInString(encoded[firstSize:])
		if second == utf8.RuneError && secondSize == 1 {
			return nil, fmt.Errorf("invalid UTF-8 in byte token")
		}
		tokenEnd := firstSize + secondSize
		token := encoded[:tokenEnd]
		value, ok := c.reverse[token]
		if !ok {
			return nil, fmt.Errorf("unknown byte token %q", token)
		}
		decoded = append(decoded, value)
		encoded = encoded[tokenEnd:]
	}
	return decoded, nil
}
