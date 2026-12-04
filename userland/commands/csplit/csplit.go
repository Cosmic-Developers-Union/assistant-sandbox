// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package csplitcmd

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/toolcompat/vfs"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/toolcompat"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/toolcompat/bre"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/toolcompat/locale"
)

var cmd = &toolcompat.Tool{
	Name:     "csplit",
	Synopsis: "Split a file into sections determined by context lines.",
	Usage:    "csplit [OPTION]... FILE PATTERN...",
}

func init() { cmd.Run = run; toolcompat.Register(cmd) }

type splitPoint struct {
	line      int
	nextStart int
	skip      bool
}

type patternSpec struct {
	raw    string
	expr   string
	offset int
	skip   bool
	regex  bool
}

type ctypeProvider interface {
	bre.ByteCtype
	Close() error
}

type ctypeOpener func(string) (ctypeProvider, error)

type collateProvider interface {
	bre.ByteEquivalence
	bre.ByteEquivalenceValidity
	bre.ByteCollationWeights
	bre.ByteCollatingElements
	Close() error
}

type collateOpener func(string) (collateProvider, error)

func run(rc *toolcompat.RunContext, args []string) int {
	return runWithLocales(rc, args, func(name string) (ctypeProvider, error) { return locale.Open(name) }, func(name string) (collateProvider, error) {
		return locale.OpenEnv(locale.StoreEnvAt(rc.Env, rc.Path), name)
	})
}

func runWithLocales(rc *toolcompat.RunContext, args []string, ctypeOpen ctypeOpener, collateOpen collateOpener) int {
	fs := toolcompat.NewFlags(cmd.Name)
	prefix := fs.StringP("prefix", "f", "xx", "use PREFIX instead of 'xx'")
	digits := fs.IntP("digits", "n", 2, "use DIGITS digits in output file names")
	suffixFormat := fs.StringP("suffix-format", "b", "", "use sprintf FORMAT instead of %02d")
	silent := fs.BoolP("silent", "s", false, "do not print output file sizes")
	quiet := fs.BoolP("quiet", "q", false, "do not print output file sizes")
	keep := fs.BoolP("keep-files", "k", false, "do not remove output files on errors")
	suppressMatched := fs.Bool("suppress-matched", false, "suppress the lines matching PATTERN")
	elideEmpty := fs.BoolP("elide-empty-files", "z", false, "remove empty output files")
	operands, code := toolcompat.Parse(rc, cmd, fs, args)
	if code >= 0 {
		return code
	}
	if len(operands) < 2 {
		return toolcompat.UsageError(rc, cmd, "missing operand")
	}
	if *digits < 1 {
		return toolcompat.UsageError(rc, cmd, "invalid number of digits: '%d'", *digits)
	}
	format := *suffixFormat
	if format == "" {
		format = "%0" + strconv.Itoa(*digits) + "d"
	}
	if err := validateSuffixFormat(format); err != nil {
		return toolcompat.UsageError(rc, cmd, "invalid suffix format '%s': %v", format, err)
	}
	tables, code := localeRegexpTables(rc, ctypeOpen, collateOpen)
	if code >= 0 {
		return code
	}

	lines, err := readLines(rc, operands[0])
	if err != nil {
		_, _ = fmt.Fprintf(rc.Err, "csplit: cannot open '%s' for reading: %v\n", operands[0], toolcompat.SysErr(err))
		return 1
	}
	points, code := resolvePatterns(rc, lines, operands[1:], *suppressMatched, tables)
	if code >= 0 {

		if *keep && len(points) > 0 {
			if _, err := writePieces(rc, lines, points, *prefix, format, *silent || *quiet, *elideEmpty); err != nil {
				_, _ = fmt.Fprintf(rc.Err, "csplit: %v\n", err)
			}
		}
		return code
	}
	created, err := writePieces(rc, lines, points, *prefix, format, *silent || *quiet, *elideEmpty)
	if err != nil {
		if !*keep {
			for _, name := range created {
				_ = vfs.Remove(rc.Path(name))
			}
		}
		_, _ = fmt.Fprintf(rc.Err, "csplit: %v\n", err)
		return 1
	}
	return 0
}

func readLines(rc *toolcompat.RunContext, name string) (lines []string, err error) {
	var r io.Reader
	if name == "-" {
		r = rc.In
		if r == nil {
			r = strings.NewReader("")
		}
	} else {
		f, err := vfs.Open(rc.Path(name))
		if err != nil {
			return nil, err
		}
		defer func() {
			err = errors.Join(err, f.Close())
		}()
		r = f
	}
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			lines = append(lines, line)
		}
		if err == io.EOF {
			return lines, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func localeRegexpTables(rc *toolcompat.RunContext, ctypeOpen ctypeOpener, collateOpen collateOpener) (*bre.LocaleByteTables, int) {
	lcCType := locale.ResolveCarried(locale.StoreEnvAt(rc.Env, rc.Path), locale.CType)
	lcCollate := locale.ResolveCarried(locale.StoreEnvAt(rc.Env, rc.Path), locale.Collate)
	var tables *bre.LocaleByteTables
	if lcCType != "C" && lcCType != "POSIX" && !locale.IsCUTF8(lcCType) {
		provider, err := ctypeOpen(lcCType)
		if err != nil {
			_, _ = fmt.Fprintf(rc.Err, "csplit: LC_CTYPE %q: %v\n", lcCType, err)
			return nil, 2
		}
		var snapshotErr error
		tables, snapshotErr = bre.SnapshotLocaleByteCtypeTables(provider)
		closeErr := provider.Close()
		if snapshotErr != nil {
			_, _ = fmt.Fprintf(rc.Err, "csplit: LC_CTYPE %q: %v\n", lcCType, snapshotErr)
			return nil, 2
		}
		if closeErr != nil {
			_, _ = fmt.Fprintf(rc.Err, "csplit: LC_CTYPE %q: %v\n", lcCType, closeErr)
			return nil, 2
		}
	} else {
		tables, _ = bre.SnapshotLocaleByteCtypeTables(nil)
	}
	if lcCollate != "C" && lcCollate != "POSIX" {
		provider, err := collateOpen(lcCollate)
		if err != nil {
			_, _ = fmt.Fprintf(rc.Err, "csplit: LC_COLLATE %q: %v\n", lcCollate, err)
			return nil, 2
		}
		var snapshotErr error
		tables, snapshotErr = tables.WithCollation(provider)
		closeErr := provider.Close()
		if snapshotErr != nil {
			_, _ = fmt.Fprintf(rc.Err, "csplit: LC_COLLATE %q: %v\n", lcCollate, snapshotErr)
			return nil, 2
		}
		if closeErr != nil {
			_, _ = fmt.Fprintf(rc.Err, "csplit: LC_COLLATE %q: %v\n", lcCollate, closeErr)
			return nil, 2
		}
	}
	return tables, -1
}

func resolvePatterns(rc *toolcompat.RunContext, lines []string, patterns []string, suppressMatched bool, tables *bre.LocaleByteTables) ([]splitPoint, int) {
	points := make([]splitPoint, 0, len(patterns))
	start := 0
	last := ""
	lastNum := 0
	lastLine := 0
	for _, pattern := range patterns {
		repeats, repeatToEOF, isRepeat, code := parseRepeat(rc, pattern)
		if code >= 0 {
			return points, code
		}
		if isRepeat {
			if last == "" {
				return points, toolcompat.UsageError(rc, cmd, "missing pattern before repeat count")
			}
			if lastNum > 0 {

				for i := 0; repeatToEOF || i < repeats; i++ {
					next := lastLine + lastNum
					if next > len(lines) {
						return points, toolcompat.UsageError(rc, cmd, "'%d': line number out of range", next)
					}
					idx := next - 1
					point := splitPoint{line: idx, nextStart: idx}
					if suppressMatched {
						point.nextStart = idx + 1
					}
					points = append(points, point)
					lastLine = next
					start = idx
				}
				continue
			}
			if repeatToEOF {
				for {
					point, nextSearch, found, code := resolveOnePattern(rc, lines, last, start, suppressMatched, tables)
					if code >= 0 {
						return points, code
					}
					if !found {
						break
					}
					points = append(points, point)
					start = nextSearch
				}
				continue
			}
			for i := 0; i < repeats; i++ {
				point, nextSearch, found, code := resolveOnePattern(rc, lines, last, start, suppressMatched, tables)
				if code >= 0 {
					return points, code
				}
				if !found {
					return points, toolcompat.UsageError(rc, cmd, "match not found: '%s'", last)
				}
				points = append(points, point)
				start = nextSearch
			}
			continue
		}
		point, nextSearch, found, code := resolveOnePattern(rc, lines, pattern, start, suppressMatched, tables)
		if code >= 0 {
			return points, code
		}
		if !found {
			return points, toolcompat.UsageError(rc, cmd, "match not found: '%s'", pattern)
		}
		points = append(points, point)
		start = nextSearch
		last = pattern
		if n, err := strconv.Atoi(pattern); err == nil {
			lastNum, lastLine = n, n
		} else {
			lastNum = 0
		}
	}
	return points, -1
}

func parseRepeat(rc *toolcompat.RunContext, pattern string) (count int, toEOF bool, repeat bool, code int) {
	if pattern == "{*}" {
		return 0, true, true, -1
	}
	if strings.HasPrefix(pattern, "{") && strings.HasSuffix(pattern, "}") {
		n, err := strconv.Atoi(pattern[1 : len(pattern)-1])
		if err != nil || n < 0 {
			return 0, false, false, toolcompat.UsageError(rc, cmd, "invalid repeat count: '%s'", pattern)
		}
		return n, false, true, -1
	}
	return 0, false, false, -1
}

func resolveOnePattern(rc *toolcompat.RunContext, lines []string, pattern string, start int, suppressMatched bool, tables *bre.LocaleByteTables) (splitPoint, int, bool, int) {
	spec, code := parsePattern(rc, pattern)
	if code >= 0 {
		return splitPoint{}, start, false, code
	}
	if !spec.regex {
		n, err := strconv.Atoi(spec.raw)
		if err != nil {
			return splitPoint{}, start, false, toolcompat.NotSupported(rc, cmd, fmt.Sprintf("pattern form '%s' (supported: line numbers, /REGEXP/[+-N], %%REGEXP%%[+-N])", pattern))
		}

		if n < 1 || n > len(lines) {
			return splitPoint{}, start, false, toolcompat.UsageError(rc, cmd, "line number out of range: '%s'", pattern)
		}
		idx := n - 1
		point := splitPoint{line: idx, nextStart: idx}
		if suppressMatched {
			point.nextStart = idx + 1
		}
		return point, idx, true, -1
	}
	matcher, err := compileMatcher(spec.expr, tables)
	if err != nil {
		return splitPoint{}, start, false, toolcompat.UsageError(rc, cmd, "invalid regular expression '%s'", spec.expr)
	}
	found := -1
	for i := start; i < len(lines); i++ {
		if ok, err := matcher.match(strings.TrimSuffix(lines[i], "\n")); err != nil {
			return splitPoint{}, start, false, toolcompat.UsageError(rc, cmd, "regular expression '%s': %v", spec.expr, err)
		} else if ok {
			found = i
			break
		}
	}
	if found < 0 {
		return splitPoint{}, start, false, -1
	}
	line := found + spec.offset
	if line < 0 || line > len(lines) {
		return splitPoint{}, start, false, toolcompat.UsageError(rc, cmd, "line number out of range: '%s'", pattern)
	}
	nextStart := line
	if suppressMatched {
		nextStart = found + 1
	}
	return splitPoint{line: line, nextStart: nextStart, skip: spec.skip}, found + 1, true, -1
}

type lineMatcher struct {
	re       *bre.Regexp
	localeRe *bre.LocaleByteRegexp
}

func compileMatcher(expr string, tables *bre.LocaleByteTables) (lineMatcher, error) {
	if tables != nil {
		re, err := bre.CompileLocaleByteRegexpTables([]byte(expr), tables, bre.ByteRegexpOptions{Syntax: bre.ByteRegexpBRE})
		return lineMatcher{localeRe: re}, err
	}
	re, err := bre.Compile(expr)
	return lineMatcher{re: re}, err
}

func (m lineMatcher) match(line string) (bool, error) {
	if m.localeRe != nil {
		return m.localeRe.MatchString(line)
	}
	return m.re.MatchStringErr(line)
}

func parsePattern(rc *toolcompat.RunContext, pattern string) (patternSpec, int) {
	spec := patternSpec{raw: pattern}
	if pattern == "" {
		return spec, -1
	}
	delim := pattern[0]
	if delim != '/' && delim != '%' {
		return spec, -1
	}
	end := findClosingDelimiter(pattern, delim)
	if end < 0 {
		return spec, toolcompat.NotSupported(rc, cmd, fmt.Sprintf("pattern form '%s' (supported: line numbers, /REGEXP/[+-N], %%REGEXP%%[+-N])", pattern))
	}
	spec.regex = true
	spec.skip = delim == '%'
	spec.expr = pattern[1:end]
	if tail := pattern[end+1:]; tail != "" {
		offset := tail
		sign := byte('+')
		if tail[0] == '+' || tail[0] == '-' {
			sign = tail[0]
			offset = tail[1:]
		}
		n, err := strconv.Atoi(offset)
		if err != nil {
			return spec, toolcompat.UsageError(rc, cmd, "invalid offset in pattern '%s'", pattern)
		}
		if sign == '-' {
			n = -n
		}
		spec.offset = n
	}
	return spec, -1
}

func findClosingDelimiter(pattern string, delim byte) int {
	escaped := false
	for i := 1; i < len(pattern); i++ {
		c := pattern[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == delim {
			return i
		}
	}
	return -1
}

func writePieces(rc *toolcompat.RunContext, lines []string, points []splitPoint, prefix, suffixFormat string, silent, elideEmpty bool) ([]string, error) {
	var created []string
	start := 0
	seq := 0
	for _, point := range points {
		if point.line < start {
			return created, fmt.Errorf("split point moved backwards")
		}
		if !point.skip {
			name, wrote, err := writePiece(rc, lines[start:point.line], prefix, suffixFormat, seq, silent, elideEmpty)
			if err != nil {
				return created, err
			}
			if wrote {
				created = append(created, name)
				seq++
			}
		}
		start = point.nextStart
	}
	name, wrote, err := writePiece(rc, lines[start:], prefix, suffixFormat, seq, silent, elideEmpty)
	if err != nil {
		return created, err
	}
	if wrote {
		created = append(created, name)
	}
	return created, nil
}

func writePiece(rc *toolcompat.RunContext, lines []string, prefix, suffixFormat string, seq int, silent, elideEmpty bool) (string, bool, error) {
	suffix, err := formatSuffix(suffixFormat, seq)
	if err != nil {
		return prefix, false, err
	}
	name := prefix + suffix
	var buf bytes.Buffer
	for _, line := range lines {
		buf.WriteString(line)
	}
	if elideEmpty && buf.Len() == 0 {
		return name, false, nil
	}
	if err := vfs.WriteFile(rc.Path(name), buf.Bytes(), 0o666); err != nil {
		return name, false, err
	}
	if !silent {
		_, _ = fmt.Fprintf(rc.Out, "%d\n", buf.Len())
	}
	return name, true, nil
}

func formatSuffix(format string, seq int) (suffix string, err error) {
	if err := validateSuffixFormat(format); err != nil {
		return "", err
	}
	defer func() {
		if r := recover(); r != nil {
			suffix = ""
			err = fmt.Errorf("requires one integer conversion")
		}
	}()
	suffix = fmt.Sprintf(goSuffixFormat(format), seq)
	if strings.Contains(suffix, "%!") {
		return "", fmt.Errorf("requires one integer conversion")
	}
	return suffix, nil
}

func goSuffixFormat(format string) string {
	var b strings.Builder
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			b.WriteByte(format[i])
			continue
		}
		if i+1 < len(format) && format[i+1] == '%' {
			b.WriteString("%%")
			i++
			continue
		}
		b.WriteByte(format[i])
		for i++; i < len(format); i++ {
			c := format[i]
			if c == 'i' || c == 'u' {
				b.WriteByte('d')
				break
			}
			b.WriteByte(c)
			if strings.ContainsRune("doxX", rune(c)) {
				break
			}
		}
	}
	return b.String()
}

func validateSuffixFormat(format string) error {
	conversions := 0
	for i := 0; i < len(format); {
		if format[i] != '%' {
			i++
			continue
		}
		i++
		if i == len(format) {
			return fmt.Errorf("requires one integer conversion")
		}
		if format[i] == '%' {
			i++
			continue
		}
		if conversions != 0 {
			return fmt.Errorf("requires one integer conversion")
		}
		conversions++
		for i < len(format) && strings.ContainsRune("#0- +", rune(format[i])) {
			i++
		}
		for i < len(format) && format[i] >= '0' && format[i] <= '9' {
			i++
		}
		if i < len(format) && format[i] == '.' {
			i++
			for i < len(format) && format[i] >= '0' && format[i] <= '9' {
				i++
			}
		}
		if i == len(format) || !strings.ContainsRune("diuoxX", rune(format[i])) {
			return fmt.Errorf("requires one integer conversion")
		}
		i++
	}
	if conversions != 1 {
		return fmt.Errorf("requires one integer conversion")
	}
	return nil
}
