// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package odcmd

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/toolcompat/vfs"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/toolcompat"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/toolcompat/locale"
)

var cmd = &toolcompat.Tool{
	Name:     "od",
	Synopsis: "Dump files in octal and other simple formats. Type aliases: -D -F -H -I -L -O -X -e -f -i -l -s.",
	Usage:    "od [OPTION]... [FILE]...",
}

var errSkipPastEOF = errors.New("cannot skip past end of combined input")

func init() { cmd.Run = run; toolcompat.Register(cmd) }

type options struct {
	addrRadix string
	formats   []dumpFormat
	endian    binary.ByteOrder
	strings   int
	limit     int64
	skip      int64
	width     int
	showAll   bool
	posix     bool
	ctype     ctypeModel
	radix     byte
}

type ctypeEncoding uint8

const (
	ctypeASCII ctypeEncoding = iota
	ctypeLatin1
	ctypeUTF8
)

type ctypeModel struct{ encoding ctypeEncoding }

type dumpFormat struct {
	kind     string
	size     int
	floatEnc floatEncoding
}

type floatEncoding uint8

const (
	floatNone floatEncoding = iota
	floatIEEE32
	floatIEEE64
	floatX87
	floatIEEE128
	floatIBMDoubleDouble
)

type cABI struct {
	charSize, shortSize, intSize, longSize int
	floatSize, doubleSize, longDoubleSize  int
	longDoubleEncoding                     floatEncoding
}

type platformProfile struct {
	abi       cABI
	endian    binary.ByteOrder
	openInput func(string) (io.ReadCloser, error)
}

func runtimeProfile() platformProfile {
	return platformProfile{
		abi:    abiFor(runtime.GOOS, runtime.GOARCH),
		endian: nativeEndianFor(runtime.GOARCH),
		openInput: func(path string) (io.ReadCloser, error) {
			return vfs.Open(path)
		},
	}
}

func abiFor(goos, goarch string) cABI {
	abi := cABI{charSize: 1, shortSize: 2, intSize: 4, floatSize: 4, doubleSize: 8}
	if goos == "windows" || goarch == "386" || goarch == "arm" || goarch == "wasm" || goarch == "mips" || goarch == "mipsle" {
		abi.longSize = 4
	} else {
		abi.longSize = 8
	}
	switch {
	case goos == "aix" && goarch == "ppc64":
		abi.longDoubleSize, abi.longDoubleEncoding = 8, floatIEEE64
	case goos == "windows" && (goarch == "386" || goarch == "amd64" || goarch == "arm64"):
		abi.longDoubleSize, abi.longDoubleEncoding = 8, floatIEEE64
	case (goos == "darwin" || goos == "ios") && goarch == "arm64":
		abi.longDoubleSize, abi.longDoubleEncoding = 8, floatIEEE64
	case (goos == "linux" || goos == "android" || goos == "darwin" || goos == "ios" || goos == "freebsd" || goos == "solaris" || goos == "illumos" || goos == "openbsd" || goos == "netbsd" || goos == "dragonfly") && goarch == "amd64":
		abi.longDoubleSize, abi.longDoubleEncoding = 16, floatX87
	case (goos == "linux" || goos == "android" || goos == "freebsd" || goos == "openbsd" || goos == "netbsd") && goarch == "386":
		abi.longDoubleSize, abi.longDoubleEncoding = 12, floatX87
	case (goos == "linux" || goos == "android" || goos == "freebsd" || goos == "openbsd" || goos == "netbsd") && goarch == "arm":
		abi.longDoubleSize, abi.longDoubleEncoding = 8, floatIEEE64
	case goos == "linux" && (goarch == "mips" || goarch == "mipsle"):
		abi.longDoubleSize, abi.longDoubleEncoding = 8, floatIEEE64
	case (goos == "linux" || goos == "android" || goos == "freebsd" || goos == "openbsd" || goos == "netbsd") && goarch == "arm64":
		abi.longDoubleSize, abi.longDoubleEncoding = 16, floatIEEE128
	case goos == "linux" && (goarch == "loong64" || goarch == "riscv64" || goarch == "s390x" || goarch == "mips64" || goarch == "mips64le"):
		abi.longDoubleSize, abi.longDoubleEncoding = 16, floatIEEE128
	case goos == "openbsd" && goarch == "riscv64":
		abi.longDoubleSize, abi.longDoubleEncoding = 16, floatIEEE128
	case goos == "linux" && (goarch == "ppc64" || goarch == "ppc64le"):
		abi.longDoubleSize, abi.longDoubleEncoding = 16, floatIBMDoubleDouble
	case (goos == "js" || goos == "wasip1") && goarch == "wasm":
		abi.longDoubleSize, abi.longDoubleEncoding = 16, floatIEEE128
	default:
		abi.longDoubleSize, abi.longDoubleEncoding = 0, floatNone
	}
	return abi
}

func nativeEndianFor(goarch string) binary.ByteOrder {
	switch goarch {
	case "mips", "mips64", "ppc64", "s390x", "sparc64":
		return binary.BigEndian
	case "386", "amd64", "arm", "arm64", "loong64", "mipsle", "mips64le", "ppc64le", "riscv64", "wasm":
		return binary.LittleEndian
	default:
		return nil
	}
}

func run(rc *toolcompat.RunContext, args []string) int {
	return runWithProfile(rc, args, runtimeProfile())
}

func runWithProfile(rc *toolcompat.RunContext, args []string, profile platformProfile) int {
	args = normalizeTraditionalLeadingOffset(args)
	args = expandFormatArgs(args)
	fs := toolcompat.NewFlags(cmd.Name)

	addrRadix := fs.StringP("address-radix", "A", "o", "select offset radix: d, o, x, or n")
	formats := fs.StringArrayP("format", "t", nil, "select output format; repeat for multiple formats")
	limitText := fs.StringP("read-bytes", "N", "", "limit dump to BYTES input bytes")
	skipText := fs.StringP("skip-bytes", "j", "0", "skip BYTES input bytes first")
	width := fs.IntP("width", "w", 16, "output BYTES bytes per line")
	endianText := fs.String("endian", "", "select byte order for multi-byte formats: little or big (default: native)")
	stringsText := fs.StringP("strings", "S", "", "output printable strings at least BYTES long")
	namedChars := fs.BoolP("named-chars", "a", false, "same as -t a")
	octalBytes := fs.BoolP("octal-bytes", "b", false, "same as -t o1")
	chars := fs.BoolP("characters", "c", false, "same as -t c")
	unsignedDecimal := fs.BoolP("unsigned-decimal-2", "d", false, "same as -t u2")
	octalWords := fs.BoolP("octal-2", "o", false, "same as -t o2")
	hexWords := fs.BoolP("hex-2", "x", false, "same as -t x2")
	showAll := fs.BoolP("output-duplicates", "v", false, "do not use * to mark line suppression")
	traditional := fs.Bool("traditional", false, "accept arguments in third traditional form")
	unsignedInt := fs.BoolP("unsigned-int", "D", false, "same as -t uI")
	floatDouble := fs.BoolP("float-double", "F", false, "same as -t fD")
	hexInt := fs.BoolP("hex-int", "H", false, "same as -t xI")
	decimalInt := fs.BoolP("decimal-int", "I", false, "same as -t dI")
	decimalLong := fs.BoolP("decimal-long", "L", false, "same as -t dL")
	octalInt := fs.BoolP("octal-int", "O", false, "same as -t oI")
	hexCap := fs.BoolP("hex-cap", "X", false, "same as -t xI")
	floatDoubleShort := fs.BoolP("float-double-short", "e", false, "same as -t fD")
	floatSingle := fs.BoolP("float-single", "f", false, "same as -t fF")
	signedInt := fs.BoolP("signed-int", "i", false, "same as -t dI")
	signedLong := fs.BoolP("signed-long", "l", false, "same as -t dL")
	signedShort := fs.BoolP("signed-short", "s", false, "same as -t d2")
	operands, code := toolcompat.ParseRequireOrder(rc, cmd, fs, args)
	if code >= 0 {
		return code
	}

	selectedFormats := make([]string, 0, len(*formats))
	explicitFormat := false
	for _, v := range *formats {
		if stripped, ok := strings.CutPrefix(v, aliasMark); ok {
			selectedFormats = append(selectedFormats, stripped)
		} else {
			explicitFormat = true
			selectedFormats = append(selectedFormats, v)
		}
	}

	if len(operands) > 0 {
		last := operands[len(operands)-1]
		plusForm := strings.HasPrefix(last, "+")
		digitForm := len(operands) == 2 && len(last) > 0 && last[0] >= '0' && last[0] <= '9'
		gateOpen := len(operands) <= 2 && !explicitFormat &&
			!fs.Lookup("address-radix").Changed &&
			!fs.Lookup("skip-bytes").Changed &&
			!fs.Lookup("read-bytes").Changed &&
			!fs.Lookup("output-duplicates").Changed
		if (gateOpen && (plusForm || digitForm)) || (*traditional && plusForm) {
			off, err := parseTraditionalOffset(strings.TrimPrefix(last, "+"))
			if err != nil || off < 0 {
				return toolcompat.UsageError(rc, cmd, "invalid offset: %q", last)
			}
			*skipText = strconv.FormatInt(off, 10)
			operands = operands[:len(operands)-1]
		}
	}
	if *traditional && len(operands) > 0 && strings.HasPrefix(operands[0], "+") {
		traditionalSkip, err := parseTraditionalOffset(strings.TrimPrefix(operands[0], "+"))
		if err != nil || traditionalSkip < 0 {
			return toolcompat.UsageError(rc, cmd, "invalid offset: %q", operands[0])
		}
		*skipText = strconv.FormatInt(traditionalSkip, 10)
		operands = operands[1:]
	}
	for _, choice := range []struct {
		on     bool
		format string
	}{
		{*namedChars, "a"},
		{*octalBytes, "o1"},
		{*chars, "c"},
		{*unsignedDecimal, "u2"},
		{*octalWords, "o2"},
		{*hexWords, "x2"},
		{*unsignedInt, "uI"},
		{*floatDouble, "fD"},
		{*hexInt, "xI"},
		{*decimalInt, "dI"},
		{*decimalLong, "dL"},
		{*octalInt, "oI"},
		{*hexCap, "xI"},
		{*floatDoubleShort, "fD"},
		{*floatSingle, "fF"},
		{*signedInt, "dI"},
		{*signedLong, "dL"},
		{*signedShort, "d2"},
	} {
		if choice.on {
			selectedFormats = append(selectedFormats, choice.format)
		}
	}
	if len(selectedFormats) == 0 {
		selectedFormats = []string{"o2"}
	}
	parsedFormats, err := parseFormats(selectedFormats, profile.abi)
	if err != nil {
		return toolcompat.UsageError(rc, cmd, "%v", err)
	}
	limit := int64(-1)
	if *limitText != "" {
		n, err := parseBytes(*limitText)
		if err != nil || n < 0 {
			return toolcompat.UsageError(rc, cmd, "invalid byte count: %q", *limitText)
		}
		limit = n
	}
	skip, err := parseBytes(*skipText)
	if err != nil || skip < 0 {
		return toolcompat.UsageError(rc, cmd, "invalid skip count: %q", *skipText)
	}
	byteOrder := profile.endian
	switch *endianText {
	case "":
	case "little":
		byteOrder = binary.LittleEndian
	case "big":
		byteOrder = binary.BigEndian
	default:
		return toolcompat.UsageError(rc, cmd, "invalid endian: %q", *endianText)
	}
	if byteOrder == nil {
		_, _ = fmt.Fprintf(rc.Err, "od: native byte order is not supported on %s/%s\n", runtime.GOOS, runtime.GOARCH)
		return 1
	}
	minString := 0
	if fs.Lookup("strings").Changed {
		minString = 3
		if *stringsText != "" {
			n, err := strconv.Atoi(*stringsText)
			if err != nil || n <= 0 {
				return toolcompat.UsageError(rc, cmd, "invalid string length: %q", *stringsText)
			}
			minString = n
		}
	}
	o := options{addrRadix: *addrRadix, formats: parsedFormats, endian: byteOrder, strings: minString, limit: limit, skip: skip, width: *width, showAll: *showAll, posix: envPresent(rc.Env, "POSIXLY_CORRECT"), radix: '.'}
	if o.addrRadix != "d" && o.addrRadix != "o" && o.addrRadix != "x" && o.addrRadix != "n" {
		return toolcompat.UsageError(rc, cmd, "invalid address radix: %q", o.addrRadix)
	}
	if o.width <= 0 {
		return toolcompat.UsageError(rc, cmd, "invalid output width: %d", o.width)
	}
	if formatsContain(parsedFormats, "c") {
		o.ctype, err = resolveCType(rc.Env)
		if err != nil {
			_, _ = fmt.Fprintf(rc.Err, "od: %v\n", err)
			return 1
		}
	}
	if formatsContainFloat(parsedFormats) {
		o.radix, err = resolveNumericRadix(rc.Env)
		if err != nil {
			_, _ = fmt.Fprintf(rc.Err, "od: %v\n", err)
			return 1
		}
	}

	r, closers, exit := openInputs(rc, operands, profile.openInput)
	if r != nil {
		w := bufio.NewWriter(rc.Out)
		if err := dump(r, w, o); err != nil {
			if errors.Is(err, errSkipPastEOF) {
				_, _ = fmt.Fprintf(rc.Err, "od: %v\n", err)
			} else {
				_, _ = fmt.Fprintf(rc.Err, "od: %v\n", toolcompat.SysErr(err))
			}
			exit = 1
		}
		if err := w.Flush(); err != nil {
			_, _ = fmt.Fprintf(rc.Err, "od: write error: %v\n", err)
			exit = 1
		}
	}
	for _, c := range closers {
		if err := c.Close(); err != nil {
			_, _ = fmt.Fprintf(rc.Err, "od: %s: close error: %v\n", c.name, toolcompat.SysErr(err))
			exit = 1
		}
	}
	return exit
}

func normalizeTraditionalLeadingOffset(args []string) []string {
	traditional := false
	needValue := false
	out := append([]string(nil), args...)
	for i, arg := range out {
		if needValue {
			needValue = false
			continue
		}
		if arg == "--" {
			break
		}
		if arg == "--traditional" {
			traditional = true
			continue
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			if traditional && strings.HasPrefix(arg, "+") {
				off, err := parseTraditionalOffset(strings.TrimPrefix(arg, "+"))
				if err == nil && off >= 0 {
					out[i] = "--skip-bytes=" + strconv.FormatInt(off, 10)
				}
			}
			break
		}
		needValue = odOptionNeedsSeparateValue(arg)
	}
	return out
}

func odOptionNeedsSeparateValue(arg string) bool {
	if strings.Contains(arg, "=") {
		return false
	}
	if len(arg) == 2 && arg[0] == '-' && valueShorthands[arg[1]] {
		return arg[1] != 'S'
	}
	return odLongOptionNeedsValue(arg)
}

const aliasMark = "\x00"

var formatAliasFlags = map[byte]string{
	'a': "a", 'b': "o1", 'c': "c", 'd': "u2", 'o': "o2", 's': "d2", 'x': "x2",
	'D': "uI", 'F': "fD", 'H': "xI", 'I': "dI", 'L': "dL", 'O': "oI", 'X': "xI",
	'e': "fD", 'f': "fF", 'i': "dI", 'l': "dL",
}

var longFormatAliasFlags = map[string]string{
	"--named-chars": "a", "--octal-bytes": "o1", "--characters": "c",
	"--unsigned-decimal-2": "u2", "--octal-2": "o2", "--hex-2": "x2",
	"--unsigned-int": "uI", "--float-double": "fD", "--hex-int": "xI",
	"--decimal-int": "dI", "--decimal-long": "dL", "--octal-int": "oI",
	"--hex-cap": "xI", "--float-double-short": "fD", "--float-single": "fF",
	"--signed-int": "dI", "--signed-long": "dL", "--signed-short": "d2",
}

var valueShorthands = map[byte]bool{'A': true, 'j': true, 'N': true, 't': true, 'S': true, 'w': true}

func expandFormatArgs(args []string) []string {
	out := make([]string, 0, len(args))
	needValue := false
	for idx, arg := range args {
		if needValue {
			out = append(out, arg)
			needValue = false
			continue
		}
		if arg == "--" {
			out = append(out, args[idx:]...)
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			out = append(out, args[idx:]...)
			break
		}
		if format, ok := longFormatAliasFlags[arg]; ok {
			out = append(out, "-t", aliasMark+format)
			continue
		}
		if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
			out = append(out, arg)
			needValue = odLongOptionNeedsValue(arg)
			continue
		}
		expanded, ok := expandShortBundle(arg)
		if !ok {
			out = append(out, arg)
			needValue = len(arg) == 2 && valueShorthands[arg[1]] && arg[1] != 'S'
			continue
		}
		out = append(out, expanded...)
		needValue = len(arg) == 2 && valueShorthands[arg[1]] && arg[1] != 'S'
	}
	return out
}

func odLongOptionNeedsValue(arg string) bool {
	if strings.Contains(arg, "=") {
		return false
	}
	switch arg {
	case "--address-radix", "--format", "--read-bytes", "--skip-bytes", "--width", "--endian":
		return true
	default:
		return false
	}
}

func expandShortBundle(arg string) ([]string, bool) {
	var out []string
	body := arg[1:]
	for i := 0; i < len(body); i++ {
		ch := body[i]
		if format, ok := formatAliasFlags[ch]; ok {
			out = append(out, "-t", aliasMark+format)
			continue
		}
		if ch == 'v' {
			out = append(out, "-v")
			continue
		}
		if valueShorthands[ch] {
			out = append(out, "-"+body[i:])
			return out, true
		}
		return nil, false
	}
	return out, true
}

type namedCloser struct {
	name string
	io.Closer
}

func openInputs(rc *toolcompat.RunContext, operands []string, openInput func(string) (io.ReadCloser, error)) (io.Reader, []namedCloser, int) {
	if len(operands) == 0 {
		if rc.In == nil {
			return strings.NewReader(""), nil, 0
		}
		return rc.In, nil, 0
	}
	var readers []io.Reader
	var closers []namedCloser
	exit := 0
	for _, name := range operands {
		if name == "-" {
			if rc.In == nil {
				readers = append(readers, strings.NewReader(""))
			} else {
				readers = append(readers, rc.In)
			}
			continue
		}
		f, err := openInput(rc.Path(name))
		if err != nil {
			_, _ = fmt.Fprintf(rc.Err, "od: %s: %v\n", name, toolcompat.SysErr(err))
			exit = 1
			continue
		}
		readers = append(readers, f)
		closers = append(closers, namedCloser{name: name, Closer: f})
	}
	if len(readers) == 0 {
		return nil, closers, exit
	}
	return io.MultiReader(readers...), closers, exit
}

func dump(r io.Reader, w *bufio.Writer, o options) error {
	if o.skip > 0 {
		n, err := io.CopyN(io.Discard, r, o.skip)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n < o.skip {
			return errSkipPastEOF
		}
	}
	if o.limit >= 0 {
		r = io.LimitReader(r, o.limit)
	}
	if o.strings > 0 {
		return dumpStrings(r, w, o)
	}
	buffered := bufio.NewReader(r)
	block := make([]byte, o.width)
	prev := make([]byte, 0, o.width)
	var prevCFields []string
	continuation := 0
	offset := o.skip
	suppressing := false
	for {
		n, err := io.ReadFull(buffered, block)
		if n > 0 {
			var cFields []string
			if formatsContain(o.formats, "c") {
				var lookahead []byte
				if o.ctype.encoding == ctypeUTF8 {

					lookahead = peekUTF8Continuation(buffered, block[:n])
				}
				cFields, continuation = renderCFields(block[:n], lookahead, o.ctype, continuation)
			}

			sameCFields := o.ctype.encoding != ctypeUTF8 || equalStrings(cFields, prevCFields)
			if !o.showAll && n == o.width && len(prev) == o.width && bytes.Equal(block[:n], prev) && sameCFields {
				if !suppressing {
					if _, werr := w.WriteString("*\n"); werr != nil {
						return werr
					}
					suppressing = true
				}
			} else {
				suppressing = false
				prev = append(prev[:0], block[:n]...)
				prevCFields = append(prevCFields[:0], cFields...)
				if werr := writeLine(w, offset, block[:n], cFields, o); werr != nil {
					return werr
				}
			}
			offset += int64(n)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if o.addrRadix != "n" {
		_, err := fmt.Fprintln(w, formatOffset(offset, o.addrRadix))
		return err
	}
	if o.posix {

		_, err := fmt.Fprintln(w)
		return err
	}
	return nil
}

func writeLine(w *bufio.Writer, offset int64, b []byte, cFields []string, o options) error {
	for i, format := range o.formats {
		if o.addrRadix != "n" {
			prefix := formatOffset(offset, o.addrRadix)
			if i > 0 {
				prefix = strings.Repeat(" ", len(prefix))
			}
			if _, err := fmt.Fprintf(w, "%s", prefix); err != nil {
				return err
			}
		}
		if o.posix && o.addrRadix == "n" {

			var formatted bytes.Buffer
			fw := bufio.NewWriter(&formatted)
			if err := writeFormat(fw, b, cFields, format, o.endian, o.radix); err != nil {
				return err
			}
			if err := fw.Flush(); err != nil {
				return err
			}
			if _, err := w.WriteString(strings.TrimPrefix(formatted.String(), " ")); err != nil {
				return err
			}
		} else if err := writeFormat(w, b, cFields, format, o.endian, o.radix); err != nil {
			return err
		}
		if _, err := w.WriteString("\n"); err != nil {
			return err
		}
	}
	return nil
}

func envPresent(env []string, name string) bool {
	prefix := name + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}
	return false
}

func writeFormat(w *bufio.Writer, b []byte, cFields []string, format dumpFormat, order binary.ByteOrder, radix byte) error {
	switch format.kind {
	case "x1":
		for _, c := range b {
			if _, err := fmt.Fprintf(w, " %02x", c); err != nil {
				return err
			}
		}
	case "x2":
		return writeInts(w, b, 2, false, 16, order)
	case "x4":
		return writeInts(w, b, 4, false, 16, order)
	case "x8":
		return writeInts(w, b, 8, false, 16, order)
	case "o1":
		for _, c := range b {
			if _, err := fmt.Fprintf(w, " %03o", c); err != nil {
				return err
			}
		}
	case "o2":
		return writeInts(w, b, 2, false, 8, order)
	case "o4":
		return writeInts(w, b, 4, false, 8, order)
	case "u1":
		for _, c := range b {
			if _, err := fmt.Fprintf(w, " %3d", c); err != nil {
				return err
			}
		}
	case "u2":
		return writeInts(w, b, 2, false, 10, order)
	case "u4":
		return writeInts(w, b, 4, false, 10, order)
	case "d1":
		for _, c := range b {
			value := int16(c)
			if c >= 0x80 {
				value -= 0x100
			}
			if _, err := fmt.Fprintf(w, " %4d", value); err != nil {
				return err
			}
		}
	case "d2":
		return writeInts(w, b, 2, true, 10, order)
	case "d4":
		return writeInts(w, b, 4, true, 10, order)
	case "d8":
		return writeInts(w, b, 8, true, 10, order)
	case "o8":
		return writeInts(w, b, 8, false, 8, order)
	case "u8":
		return writeInts(w, b, 8, false, 10, order)
	case "f4":
		for _, v := range words(b, 4, order) {
			if v > uint64(^uint32(0)) {
				return fmt.Errorf("32-bit float word exceeds uint32")
			}
			if _, err := fmt.Fprintf(w, " %s", localizeRadix(fmt.Sprintf("%.7g", math.Float32frombits(uint32(v))), radix)); err != nil {
				return err
			}
		}
	case "f8":
		for _, v := range words(b, 8, order) {
			if _, err := fmt.Fprintf(w, " %s", localizeRadix(fmt.Sprintf("%.14g", math.Float64frombits(v)), radix)); err != nil {
				return err
			}
		}
	case "f12", "f16":
		return writeLongDoubles(w, b, format, order, radix)
	case "c":
		for _, field := range cFields {
			if err := writeCField(w, field); err != nil {
				return err
			}
		}
	case "a":
		for _, c := range b {
			if _, err := fmt.Fprintf(w, " %3s", namedChar(c)); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeCField(w io.Writer, field string) error {
	width := utf8.RuneCountInString(field)
	padding := 3 - width
	if padding < 0 {
		padding = 0
	}
	text := strings.Repeat(" ", 1+padding) + field
	n, err := io.WriteString(w, text)
	if err == nil && n != len(text) {
		return io.ErrShortWrite
	}
	return err
}

func writeLongDoubles(w io.Writer, b []byte, format dumpFormat, order binary.ByteOrder, radix byte) error {
	for i := 0; i < len(b); i += format.size {
		item := make([]byte, format.size)
		copy(item, b[i:min(i+format.size, len(b))])
		var value exactFloat
		switch format.floatEnc {
		case floatX87:
			value = decodeX87(item, order)
		case floatIEEE128:
			value = decodeIEEE128(item, order)
		case floatIBMDoubleDouble:
			value = decodeIBMDoubleDouble(item, order)
		default:
			return fmt.Errorf("unsupported %d-byte long double representation", format.size)
		}
		text := localizeRadix(value.text(longDoubleDigits(format.floatEnc)), radix)
		if _, err := fmt.Fprintf(w, " %s", text); err != nil {
			return err
		}
	}
	return nil
}

func formatsContain(formats []dumpFormat, kind string) bool {
	for _, format := range formats {
		if format.kind == kind {
			return true
		}
	}
	return false
}

func formatsContainFloat(formats []dumpFormat) bool {
	for _, format := range formats {
		if format.floatEnc != floatNone {
			return true
		}
	}
	return false
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func missingUTF8SuffixBytes(block []byte) int {
	prefix, want := incompleteUTF8Suffix(block)
	if prefix == nil {
		return 0
	}
	return want - len(prefix)
}

func incompleteUTF8Suffix(block []byte) ([]byte, int) {
	if len(block) == 0 {
		return nil, 0
	}
	start := len(block) - 1
	for start > 0 && len(block)-start < utf8.UTFMax && block[start]&0xc0 == 0x80 {
		start--
	}
	prefix := block[start:]
	if utf8.FullRune(prefix) {
		return nil, 0
	}
	var want int
	switch first := prefix[0]; {
	case first >= 0xc2 && first <= 0xdf:
		want = 2
	case first >= 0xe0 && first <= 0xef:
		want = 3
	case first >= 0xf0 && first <= 0xf4:
		want = 4
	default:
		return nil, 0
	}
	for _, c := range prefix[1:] {
		if c&0xc0 != 0x80 {
			return nil, 0
		}
	}
	if len(prefix) >= want {
		return nil, 0
	}
	return prefix, want
}

func peekUTF8Continuation(r *bufio.Reader, block []byte) []byte {
	prefix, want := incompleteUTF8Suffix(block)
	if prefix == nil {
		return nil
	}
	need := want - len(prefix)
	var peeked []byte
	for n := 1; n <= need; n++ {
		p, err := r.Peek(n)
		peeked = p
		candidate := append(append([]byte(nil), prefix...), p...)
		if utf8.FullRune(candidate) || err != nil {
			break
		}
	}
	return peeked
}

func resolveCType(env []string) (ctypeModel, error) {
	name := locale.Resolve(env, locale.CType)
	base, codeset := splitLocale(name)
	switch {
	case (base == "C" || base == "POSIX") && codeset == "":
		return ctypeModel{encoding: ctypeASCII}, nil
	case (base == "C" || base == "POSIX" || strings.EqualFold(base, "de_DE")) && normalizeCodeset(codeset) == "UTF8":
		return ctypeModel{encoding: ctypeUTF8}, nil
	case strings.EqualFold(base, "de_DE") && normalizeCodeset(codeset) == "ISO88591":
		return ctypeModel{encoding: ctypeLatin1}, nil
	default:
		return ctypeModel{}, fmt.Errorf("LC_CTYPE %q is unavailable; supported locales are C/POSIX, their UTF-8 aliases, de_DE.UTF-8, and de_DE.ISO-8859-1", name)
	}
}

func resolveNumericRadix(env []string) (byte, error) {
	name := locale.Resolve(env, locale.Numeric)
	base, codeset := splitLocale(name)
	switch {
	case (base == "C" || base == "POSIX") && (codeset == "" || normalizeCodeset(codeset) == "UTF8"):
		return '.', nil
	case strings.EqualFold(base, "de_DE"):
		switch normalizeCodeset(codeset) {
		case "", "UTF8", "ISO88591", "ISO885915":
			return ',', nil
		}
	}
	return 0, fmt.Errorf("LC_NUMERIC %q is unavailable; supported locales are C/POSIX and de_DE", name)
}

func splitLocale(name string) (base, codeset string) {
	name, _, _ = strings.Cut(name, "@")
	base, codeset, _ = strings.Cut(name, ".")
	return base, codeset
}

func normalizeCodeset(name string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", "_", "").Replace(name))
}

func localizeRadix(text string, radix byte) string {
	if radix == '.' {
		return text
	}
	return strings.Replace(text, ".", string(radix), 1)
}

func renderCFields(block, lookahead []byte, model ctypeModel, continuation int) ([]string, int) {
	fields := make([]string, len(block))
	i := 0
	for i < len(block) && continuation > 0 {
		fields[i] = "**"
		i++
		continuation--
	}
	for i < len(block) {
		if model.encoding != ctypeUTF8 {
			fields[i] = cCharSingleByte(block[i], model.encoding)
			i++
			continue
		}

		available := append(append([]byte(nil), block[i:]...), lookahead...)
		r, size := utf8.DecodeRune(available)
		if r == utf8.RuneError && size == 1 {
			fields[i] = fmt.Sprintf("%03o", block[i])
			i++
			continue
		}
		if size == 1 {
			fields[i] = cCharSingleByte(block[i], ctypeASCII)
			i++
			continue
		}
		if !unicode.IsPrint(r) {
			for j := 0; j < size && i+j < len(block); j++ {
				fields[i+j] = fmt.Sprintf("%03o", block[i+j])
			}
			i += min(size, len(block)-i)
			continue
		}

		fields[i] = string(available[:size])
		inside := min(size, len(block)-i)
		for j := 1; j < inside; j++ {
			fields[i+j] = "**"
		}
		continuation = size - inside
		i += inside
	}
	return fields, continuation
}

func cCharSingleByte(c byte, encoding ctypeEncoding) string {
	switch c {
	case 0:
		return "\\0"
	case '\a':
		return "\\a"
	case '\b':
		return "\\b"
	case '\t':
		return "\\t"
	case '\n':
		return "\\n"
	case '\v':
		return "\\v"
	case '\f':
		return "\\f"
	case '\r':
		return "\\r"
	}
	if c >= 32 && c <= 126 || encoding == ctypeLatin1 && c >= 0xa0 {
		return string([]byte{c})
	}
	return fmt.Sprintf("%03o", c)
}

func longDoubleDigits(enc floatEncoding) int {
	switch enc {
	case floatIEEE128:
		return 34
	case floatIBMDoubleDouble:
		return 33
	default:
		return 20
	}
}

type floatClass uint8

const (
	floatFinite floatClass = iota
	floatInfinity
	floatNaN
)

type exactFloat struct {
	class    floatClass
	negative bool
	shortest bool
	value    *big.Float
}

func (f exactFloat) text(digits int) string {
	switch f.class {
	case floatInfinity:
		if f.negative {
			return "-inf"
		}
		return "inf"
	case floatNaN:
		return "nan"
	}
	if f.value == nil || f.value.Sign() == 0 {
		if f.negative {
			return "-0"
		}
		return "0"
	}
	if f.shortest {
		return f.value.Text('g', -1)
	}
	return f.value.Text('g', digits)
}

func finiteBinaryFloat(significand *big.Int, exponent int, precision uint, negative bool) exactFloat {
	value := new(big.Float).SetPrec(precision).SetMode(big.ToNearestEven).SetInt(significand)
	value.SetMantExp(value, exponent)
	if negative {
		value.Neg(value)
	}
	return exactFloat{negative: negative, value: value}
}

func decodeX87(item []byte, order binary.ByteOrder) exactFloat {
	if order == binary.BigEndian {
		reverseBytes(item)
	}
	if len(item) < 10 {
		return exactFloat{class: floatNaN}
	}
	sig := binary.LittleEndian.Uint64(item[:8])
	se := binary.LittleEndian.Uint16(item[8:10])
	negative := se&0x8000 != 0
	exponent := int(se & 0x7fff)
	switch exponent {
	case 0:
		return finiteBinaryFloat(new(big.Int).SetUint64(sig), 1-16383-63, 64, negative)
	case 0x7fff:
		if sig == uint64(1)<<63 {
			return exactFloat{class: floatInfinity, negative: negative}
		}
		return exactFloat{class: floatNaN, negative: negative}
	default:
		return finiteBinaryFloat(new(big.Int).SetUint64(sig), exponent-16383-63, 64, negative)
	}
}

func decodeIEEE128(item []byte, order binary.ByteOrder) exactFloat {
	if len(item) < 16 {
		return exactFloat{class: floatNaN}
	}
	var hi, lo uint64
	if order == binary.BigEndian {
		hi, lo = binary.BigEndian.Uint64(item[:8]), binary.BigEndian.Uint64(item[8:])
	} else {
		lo, hi = binary.LittleEndian.Uint64(item[:8]), binary.LittleEndian.Uint64(item[8:])
	}
	negative := hi>>63 != 0
	exponent := int((hi >> 48) & 0x7fff)
	fracHi := hi & (uint64(1)<<48 - 1)
	significand := new(big.Int).SetUint64(fracHi)
	significand.Lsh(significand, 64)
	significand.Or(significand, new(big.Int).SetUint64(lo))
	switch exponent {
	case 0:
		return finiteBinaryFloat(significand, 1-16383-112, 113, negative)
	case 0x7fff:
		if fracHi == 0 && lo == 0 {
			return exactFloat{class: floatInfinity, negative: negative}
		}
		return exactFloat{class: floatNaN, negative: negative}
	default:
		significand.SetBit(significand, 112, 1)
		return finiteBinaryFloat(significand, exponent-16383-112, 113, negative)
	}
}

type binaryTerm struct {
	class       floatClass
	negative    bool
	significand *big.Int
	exponent    int
}

func decodeBinary64Term(bits uint64) binaryTerm {
	negative := bits>>63 != 0
	exponent := int((bits >> 52) & 0x7ff)
	fraction := bits & (uint64(1)<<52 - 1)
	switch exponent {
	case 0:
		return binaryTerm{negative: negative, significand: new(big.Int).SetUint64(fraction), exponent: 1 - 1023 - 52}
	case 0x7ff:
		if fraction == 0 {
			return binaryTerm{class: floatInfinity, negative: negative}
		}
		return binaryTerm{class: floatNaN, negative: negative}
	default:
		return binaryTerm{negative: negative, significand: new(big.Int).SetUint64(fraction | uint64(1)<<52), exponent: exponent - 1023 - 52}
	}
}

func decodeIBMDoubleDouble(item []byte, order binary.ByteOrder) exactFloat {
	if len(item) < 16 {
		return exactFloat{class: floatNaN}
	}
	hiBits := order.Uint64(item[:8])
	loBits := order.Uint64(item[8:16])
	hi := decodeBinary64Term(hiBits)
	lo := decodeBinary64Term(loBits)
	if hi.class == floatNaN || lo.class == floatNaN {
		return exactFloat{class: floatNaN}
	}
	if hi.class == floatInfinity || lo.class == floatInfinity {
		if hi.class == floatInfinity && lo.class == floatInfinity && hi.negative != lo.negative {
			return exactFloat{class: floatNaN}
		}
		if hi.class == floatInfinity {
			return exactFloat{class: floatInfinity, negative: hi.negative}
		}
		return exactFloat{class: floatInfinity, negative: lo.negative}
	}
	commonExponent := min(hi.exponent, lo.exponent)
	hiInt := new(big.Int).Lsh(new(big.Int).Set(hi.significand), uint(hi.exponent-commonExponent))
	loInt := new(big.Int).Lsh(new(big.Int).Set(lo.significand), uint(lo.exponent-commonExponent))
	if hi.negative {
		hiInt.Neg(hiInt)
	}
	if lo.negative {
		loInt.Neg(loInt)
	}
	sum := new(big.Int).Add(hiInt, loInt)
	negative := sum.Sign() < 0
	if sum.Sign() == 0 {
		return exactFloat{negative: hi.negative}
	}
	if negative {
		sum.Neg(sum)
	}
	result := finiteBinaryFloat(sum, commonExponent, uint(sum.BitLen()), negative)

	result.shortest = hiBits>>52&0x7ff == 0 && loBits>>52&0x7ff == 0
	return result
}

func reverseBytes(b []byte) {
	for left, right := 0, len(b)-1; left < right; left, right = left+1, right-1 {
		b[left], b[right] = b[right], b[left]
	}
}

func writeInts(w *bufio.Writer, b []byte, size int, signed bool, base int, order binary.ByteOrder) error {
	for _, v := range words(b, size, order) {
		if signed {
			shift := uint(64 - size*8)
			sv := int64(v<<shift) >> shift
			if _, err := fmt.Fprintf(w, intFormat(base, size, true), sv); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintf(w, intFormat(base, size, false), v); err != nil {
			return err
		}
	}
	return nil
}

func intFormat(base, size int, signed bool) string {
	if signed {
		return " %d"
	}
	switch base {
	case 8:
		return " %0" + strconv.Itoa(size*3) + "o"
	case 16:
		return " %0" + strconv.Itoa(size*2) + "x"
	default:
		return " %d"
	}
}

func words(b []byte, size int, order binary.ByteOrder) []uint64 {
	var out []uint64
	for i := 0; i < len(b); i += size {
		var buf [8]byte
		chunk := b[i:min(i+size, len(b))]

		copy(buf[:], chunk)
		switch size {
		case 1:
			out = append(out, uint64(buf[0]))
		case 2:
			out = append(out, uint64(order.Uint16(buf[:2])))
		case 4:
			out = append(out, uint64(order.Uint32(buf[:4])))
		case 8:
			out = append(out, order.Uint64(buf[:8]))
		}
	}
	return out
}

func dumpStrings(r io.Reader, w *bufio.Writer, o options) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	start := -1
	for i, c := range data {
		if isStringByte(c) {
			if start < 0 {
				start = i
			}
			continue
		}
		if c == 0 && start >= 0 && i-start >= o.strings {
			if o.addrRadix != "n" {
				if _, err := fmt.Fprintf(w, "%s ", formatOffset(o.skip+int64(start), o.addrRadix)); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintf(w, "%s\n", data[start:i]); err != nil {
				return err
			}
		}
		start = -1
	}
	return nil
}

func isStringByte(c byte) bool {
	return c >= 32 && c <= 126
}

func parseFormats(values []string, abi cABI) ([]dumpFormat, error) {
	var formats []dumpFormat
	for _, value := range values {
		original := value
		if alias, ok := formatAliases[value]; ok {
			value = alias
		}
		if value == "" {
			return nil, fmt.Errorf("unsupported output format: %q", original)
		}
		fmts, err := parseConcatenatedFormats(value, abi)
		if err != nil {
			return nil, err
		}
		formats = append(formats, fmts...)
	}
	return formats, nil
}

func parseConcatenatedFormats(s string, abi cABI) ([]dumpFormat, error) {
	var formats []dumpFormat
	i := 0
	for i < len(s) {

		matched := false
		for name, alias := range formatAliases {
			if len(name) > 1 && strings.HasPrefix(s[i:], name) {
				typeChar := alias[0]
				i += len(name)
				start := i
				for i < len(s) && s[i] >= '0' && s[i] <= '9' {
					i++
				}
				if i == start && i < len(s) && s[i] >= 'A' && s[i] <= 'Z' {
					i++
				}
				sizeText := s[start:i]
				if sizeText == "" {
					formats = append(formats, parseFormatWithDefault(string(typeChar), abi))
				} else {
					f, err := formatForType(typeChar, sizeText, s, abi)
					if err != nil {
						return nil, err
					}
					formats = append(formats, f)
				}
				matched = true
				break
			}
		}

		if matched {
			continue
		}

		if i >= len(s) || !isFormatTypeChar(s[i]) {
			return nil, fmt.Errorf("unsupported output format: %q", s)
		}

		typeChar := s[i]
		i++

		if typeChar == 'a' || typeChar == 'c' {
			formats = append(formats, dumpFormat{kind: string(typeChar), size: 1})
			continue
		}

		namedSize := ""
		for _, name := range []string{"char", "short", "int", "long"} {
			if strings.HasPrefix(s[i:], name) {
				namedSize = name
				break
			}
		}
		if namedSize != "" {
			i += len(namedSize)
			f, err := formatForType(typeChar, namedSize, s, abi)
			if err != nil {
				return nil, err
			}
			formats = append(formats, f)
			continue
		}

		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start && i < len(s) && s[i] >= 'A' && s[i] <= 'Z' {
			i++
		}
		sizeText := s[start:i]
		if sizeText == "" {
			formats = append(formats, parseFormatWithDefault(string(typeChar), abi))
			continue
		}
		f, err := formatForType(typeChar, sizeText, s, abi)
		if err != nil {
			return nil, err
		}
		formats = append(formats, f)
	}

	return formats, nil
}

func formatForType(typeChar byte, sizeText, spec string, abi cABI) (dumpFormat, error) {
	if typeChar != 'x' && typeChar != 'o' && typeChar != 'u' && typeChar != 'd' && typeChar != 'f' {
		return dumpFormat{}, fmt.Errorf("unsupported output format: %q", spec)
	}
	if typeChar == 'f' {
		size, enc, ok := floatSize(sizeText, abi)
		if !ok {
			return dumpFormat{}, fmt.Errorf("unsupported output format: %q", spec)
		}
		return dumpFormat{kind: "f" + strconv.Itoa(size), size: size, floatEnc: enc}, nil
	}
	if n, ok := integerSize(sizeText, abi); ok {
		sizeText = strconv.Itoa(n)
	}
	size, err := strconv.Atoi(sizeText)
	if err != nil || (size != 1 && size != 2 && size != 4 && size != 8) {
		return dumpFormat{}, fmt.Errorf("unsupported output format: %q", spec)
	}
	return dumpFormat{kind: string(typeChar) + strconv.Itoa(size), size: size}, nil
}

func integerSize(mod string, abi cABI) (int, bool) {
	switch mod {
	case "C", "char":
		return abi.charSize, true
	case "S", "short":
		return abi.shortSize, true
	case "I", "int":
		return abi.intSize, true
	case "L", "long":
		return abi.longSize, true
	}
	return 0, false
}

func floatSize(mod string, abi cABI) (int, floatEncoding, bool) {
	switch mod {
	case "F":
		return abi.floatSize, floatIEEE32, abi.floatSize == 4
	case "D":
		return abi.doubleSize, floatIEEE64, abi.doubleSize == 8
	case "L":
		return abi.longDoubleSize, abi.longDoubleEncoding,
			abi.longDoubleSize > 0 && abi.longDoubleEncoding != floatNone
	}
	size, err := strconv.Atoi(mod)
	if err != nil || size <= 0 {
		return 0, floatNone, false
	}
	float32ABI := abi.floatSize == 4
	float64ABI := abi.doubleSize == 8
	switch {
	case float32ABI && size == 4:
		return size, floatIEEE32, true
	case float64ABI && size == 8:
		return size, floatIEEE64, true
	case size == abi.longDoubleSize && abi.longDoubleEncoding != floatNone:
		return size, abi.longDoubleEncoding, true
	default:
		return 0, floatNone, false
	}
}

func parseFormatWithDefault(prefix string, abi cABI) dumpFormat {
	switch prefix {
	case "f":
		return dumpFormat{kind: "f" + strconv.Itoa(abi.doubleSize), size: abi.doubleSize, floatEnc: floatIEEE64}
	case "a", "c":
		return dumpFormat{kind: prefix, size: 1}
	default:
		return dumpFormat{kind: prefix + strconv.Itoa(abi.intSize), size: abi.intSize}
	}
}

func isFormatTypeChar(c byte) bool {
	return c == 'a' || c == 'c' || c == 'd' || c == 'f' || c == 'o' || c == 'u' || c == 'x'
}

var formatAliases = map[string]string{
	"char":     "c",
	"ascii":    "a",
	"named":    "a",
	"float":    "fF",
	"double":   "fD",
	"octal":    "o",
	"hex":      "x",
	"signed":   "d",
	"unsigned": "u",
}

func formatOffset(n int64, radix string) string {
	switch radix {
	case "d":
		return fmt.Sprintf("%07d", n)
	case "x":

		return fmt.Sprintf("%06x", n)
	default:
		return fmt.Sprintf("%07o", n)
	}
}

func parseTraditionalOffset(s string) (int64, error) {
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		return strconv.ParseInt(s[2:], 16, 64)
	}
	mult := int64(1)
	if strings.HasSuffix(s, "b") {
		mult = 512
		s = strings.TrimSuffix(s, "b")
	}
	base := 8
	if strings.HasSuffix(s, ".") {
		base = 10
		s = strings.TrimSuffix(s, ".")
	}
	n, err := strconv.ParseInt(s, base, 64)
	if err != nil {
		return 0, err
	}
	if mult != 0 && n > math.MaxInt64/mult {
		return 0, strconv.ErrRange
	}
	return n * mult, nil
}

var asciiNames = [...]string{
	"nul", "soh", "stx", "etx", "eot", "enq", "ack", "bel",
	"bs", "ht", "nl", "vt", "ff", "cr", "so", "si",
	"dle", "dc1", "dc2", "dc3", "dc4", "nak", "syn", "etb",
	"can", "em", "sub", "esc", "fs", "gs", "rs", "us", "sp",
}

func namedChar(c byte) string {
	c &= 0x7f
	if int(c) < len(asciiNames) {
		return asciiNames[c]
	}
	if c == 0x7f {
		return "del"
	}
	return string(c)
}

var multipliers = map[string]int64{
	"":    1,
	"b":   512,
	"k":   1024,
	"m":   1024 * 1024,
	"kB":  1000,
	"K":   1024,
	"KB":  1000,
	"M":   1024 * 1024,
	"MB":  1000 * 1000,
	"G":   1024 * 1024 * 1024,
	"GB":  1000 * 1000 * 1000,
	"KiB": 1024,
	"MiB": 1024 * 1024,
	"GiB": 1024 * 1024 * 1024,
}

func parseBytes(s string) (int64, error) {
	base := 10
	digitsStart := 0
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		base = 16
		digitsStart = 2
	} else if len(s) > 0 && s[0] == '0' {
		base = 8
	}

	i := digitsStart
	for i < len(s) && digitInBase(s[i], base) {
		i++
	}
	if i == digitsStart {
		return 0, strconv.ErrSyntax
	}
	n, err := strconv.ParseInt(s[digitsStart:i], base, 64)
	if err != nil {
		return 0, err
	}
	m, ok := multipliers[s[i:]]
	if !ok {
		return 0, strconv.ErrSyntax
	}
	if m != 0 && n > math.MaxInt64/m {
		return 0, strconv.ErrRange
	}
	return n * m, nil
}

func digitInBase(c byte, base int) bool {
	if c >= '0' && c <= '9' {
		return int(c-'0') < base
	}
	if base == 16 {
		return c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
	}
	return false
}
