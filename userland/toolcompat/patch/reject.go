// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package patch

import "fmt"

func WriteReject(oldName, newName string, hunks []Hunk) []byte {
	return WriteRejectFormat(oldName, newName, FormatUnified, hunks)
}

func WriteRejectFormat(oldName, newName string, format Format, hunks []Hunk) []byte {

	_ = format
	return writeContextReject(oldName, newName, hunks)
}

func writeContextReject(oldName, newName string, hunks []Hunk) []byte {
	var out []byte
	if oldName != "" || newName != "" {
		out = append(out, fmt.Appendf(nil, "*** %s\n--- %s\n", oldName, newName)...)
	}
	for _, h := range hunks {
		hasDelete, hasAdd := false, false
		for _, l := range h.Lines {
			hasDelete = hasDelete || l.Kind == LineDelete
			hasAdd = hasAdd || l.Kind == LineAdd
		}
		out = append(out, "***************\n"...)
		out = append(out, fmt.Appendf(nil, "*** %s ****\n", contextRangeText(h.OldStart, h.OldCount))...)
		for _, l := range h.Lines {
			if l.Kind == LineAdd {
				continue
			}
			mark := "  "
			if l.Kind == LineDelete {
				mark = "- "
				if hasAdd {
					mark = "! "
				}
			}
			out = appendContextRejectLine(out, mark, l)
		}
		out = append(out, fmt.Appendf(nil, "--- %s ----\n", contextRangeText(h.NewStart, h.NewCount))...)
		for _, l := range h.Lines {
			if l.Kind == LineDelete {
				continue
			}
			mark := "  "
			if l.Kind == LineAdd {
				mark = "+ "
				if hasDelete {
					mark = "! "
				}
			}
			out = appendContextRejectLine(out, mark, l)
		}
	}
	return out
}

func appendContextRejectLine(out []byte, mark string, line HunkLine) []byte {
	out = append(out, mark...)
	out = append(out, line.Text...)
	out = append(out, '\n')
	if line.NoEOL {
		out = append(out, "\\ No newline at end of file\n"...)
	}
	return out
}

func contextRangeText(start0, count int) string {
	if count <= 1 {
		return fmt.Sprintf("%d", start0+count)
	}
	return fmt.Sprintf("%d,%d", start0+1, start0+count)
}
