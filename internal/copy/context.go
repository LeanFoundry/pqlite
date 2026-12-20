package copy

import (
	"strconv"
	"unicode/utf8"
)

// maxDisplay is MAX_COPY_DATA_DISPLAY (copyfrom.c:335).
const maxDisplay = 100

// Clip is CopyLimitPrintoutLength (copyfrom.c:332-356): s up to its first byte 0 (the C string), cut
// to at most 100 bytes without splitting a character, with "..." after it if it was cut.
func Clip(s []byte) string {
	if i := indexZero(s); i >= 0 {
		s = s[:i]
	}
	if len(s) <= maxDisplay {
		return string(s)
	}
	n := maxDisplay
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return string(s[:n]) + "..."
}

// ColumnContext is the CONTEXT of an error that concerns one column (CopyFromErrorCallback,
// copyfrom.c:254-325): rel is the name of the relation without schema. val is the field as read; null is
// true for a NULL field.
func ColumnContext(rel string, line uint64, col string, val []byte, null bool) string {
	s := "COPY " + rel + ", line " + strconv.FormatUint(line, 10) + ", column " + col + ": "
	if null {
		return s + "null input"
	}
	return s + "\"" + Clip(val) + "\""
}

// LineContext is the CONTEXT of an error that concerns a line that has been read.
func LineContext(rel string, line uint64, data []byte) string {
	return "COPY " + rel + ", line " + strconv.FormatUint(line, 10) + ": \"" + Clip(data) + "\""
}

// LineNumberContext is the CONTEXT of an error that concerns a line without showing it: the line
// could not be read, or the error comes from the flush of a batch.
func LineNumberContext(rel string, line uint64) string {
	return "COPY " + rel + ", line " + strconv.FormatUint(line, 10)
}
