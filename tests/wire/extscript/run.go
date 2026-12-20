// Package extscript holds the scripts of extended-protocol conversations and
// the code that plays one against a server and prints every reply as a line of
// text. tests/wire/recordext records the traces from the reference
// PostgreSQL 18.7 and tests/wire TestExtendedTraces replays the same scripts
// against pqlite.
package extscript

import (
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

// Script is a named conversation. Every object it creates carries the prefix
// "ext_<name>_" and the last step drops it.
type Script struct {
	Name  string
	Steps []Step
}

// Step sends Send, then reads the replies: exactly Replies messages if Replies
// is above 0 (the step ends in a Flush that Run adds), else up to the
// Syncs-th ReadyForQuery (Syncs 0 means 1). A COPY IN waits for CopyData: the
// step that starts it counts the CopyInResponse among its Replies and the next
// step sends CopyData, CopyDone or CopyFail.
type Step struct {
	Name    string
	Send    []pgproto3.FrontendMessage
	Replies int
	Syncs   int
}

// StepResult is what one step sent and got back: "> " lines for the messages
// sent, "< " lines for the replies.
type StepResult struct {
	Name  string
	Lines []string
}

// pending is an Execute or Query whose reply has not ended: the result
// formats of its DataRows.
type pending struct {
	formats []int16
	simple  bool
}

// Run connects to addr as user (no password), plays the script and returns one
// result per step. If a read fails the results so far, the failed step
// included, come back with the error.
func Run(addr, user, database string, s Script, timeout time.Duration) ([]StepResult, error) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	fe := pgproto3.NewFrontend(conn, conn)
	recv := func() (pgproto3.BackendMessage, error) {
		conn.SetReadDeadline(time.Now().Add(timeout))
		return fe.Receive()
	}
	fe.Send(&pgproto3.StartupMessage{
		ProtocolVersion: pgproto3.ProtocolVersion30,
		Parameters:      map[string]string{"user": user, "database": database},
	})
	if err := fe.Flush(); err != nil {
		return nil, err
	}
	for ready := false; !ready; {
		m, err := recv()
		if err != nil {
			return nil, fmt.Errorf("startup: %w", err)
		}
		switch m := m.(type) {
		case *pgproto3.ReadyForQuery:
			ready = true
		case *pgproto3.ErrorResponse:
			return nil, fmt.Errorf("startup: server error %s: %s", m.Code, m.Message)
		}
	}

	portals := map[string][]int16{} // result formats of the last Bind of each portal name
	var queue []pending
	var out []StepResult
	for _, st := range s.Steps {
		res := StepResult{Name: st.Name}
		send := st.Send
		if st.Replies > 0 {
			send = append(send[:len(send):len(send)], &pgproto3.Flush{})
		}
		for _, m := range send {
			res.Lines = append(res.Lines, "> "+formatSent(m))
			switch m := m.(type) {
			case *pgproto3.Bind:
				portals[m.DestinationPortal] = m.ResultFormatCodes
			case *pgproto3.Execute:
				queue = append(queue, pending{formats: portals[m.Portal]})
			case *pgproto3.Query:
				queue = append(queue, pending{simple: true})
			}
			fe.Send(m)
		}
		if err := fe.Flush(); err != nil {
			return append(out, res), err
		}
		syncs := max(st.Syncs, 1)
		for n := 0; ; {
			m, err := recv()
			if err != nil {
				return append(out, res), fmt.Errorf("step %q: %w", st.Name, err)
			}
			n++
			var formats []int16
			if len(queue) > 0 {
				formats = queue[0].formats
			}
			res.Lines = append(res.Lines, "< "+formatReply(m, formats))
			switch m.(type) {
			case *pgproto3.CommandComplete, *pgproto3.PortalSuspended, *pgproto3.EmptyQueryResponse:
				if len(queue) > 0 && !queue[0].simple {
					queue = queue[1:]
				}
			case *pgproto3.ErrorResponse:
				queue = nil
			case *pgproto3.ReadyForQuery:
				queue = nil
				syncs--
			}
			if st.Replies > 0 && n == st.Replies || st.Replies == 0 && syncs == 0 {
				break
			}
		}
		out = append(out, res)
	}
	return out, nil
}

// Format returns the text of a trace file: "## name" before each step, then
// its lines.
func Format(steps []StepResult) string {
	var b strings.Builder
	for _, s := range steps {
		b.WriteString("## " + s.Name + "\n")
		for _, l := range s.Lines {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

// ParseTrace is the inverse of Format.
func ParseTrace(text string) ([]StepResult, error) {
	var out []StepResult
	for i, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if name, ok := strings.CutPrefix(l, "## "); ok {
			out = append(out, StepResult{Name: name})
		} else if len(out) == 0 {
			return nil, fmt.Errorf("line %d: %q comes before the first step", i+1, l)
		} else {
			out[len(out)-1].Lines = append(out[len(out)-1].Lines, l)
		}
	}
	return out, nil
}

// oneLine keeps a field on one line.
func oneLine(s string) string { return strings.ReplaceAll(s, "\n", `\n`) }

// formatValue prints one parameter or column value: NULL, a quoted string for a
// text value, 0x and hex for a binary one.
func formatValue(v []byte, format int16) string {
	switch {
	case v == nil:
		return "NULL"
	case format == 1:
		return "0x" + hex.EncodeToString(v)
	}
	return strconv.Quote(string(v))
}

// formatOf is the format code of item i under the rules of Bind: no code means
// text, one code applies to all.
func formatOf(codes []int16, i int) int16 {
	switch {
	case len(codes) == 0:
		return 0
	case len(codes) == 1:
		return codes[0]
	case i < len(codes):
		return codes[i]
	}
	return 0
}

func formatCodes(codes []int16) string {
	s := make([]string, len(codes))
	for i, c := range codes {
		s[i] = strconv.Itoa(int(c))
	}
	return "[" + strings.Join(s, ",") + "]"
}

func copyFormats(codes []uint16) string {
	c := make([]int16, len(codes))
	for i, f := range codes {
		c[i] = int16(f)
	}
	return formatCodes(c)
}

func formatSent(m pgproto3.FrontendMessage) string {
	switch m := m.(type) {
	case *pgproto3.Query:
		return "Query " + strconv.Quote(m.String)
	case *pgproto3.Parse:
		oids := make([]string, len(m.ParameterOIDs))
		for i, o := range m.ParameterOIDs {
			oids[i] = strconv.Itoa(int(o))
		}
		return fmt.Sprintf("Parse %q %q [%s]", m.Name, m.Query, strings.Join(oids, ","))
	case *pgproto3.Bind:
		vals := make([]string, len(m.Parameters))
		for i, v := range m.Parameters {
			vals[i] = formatValue(v, formatOf(m.ParameterFormatCodes, i))
		}
		return fmt.Sprintf("Bind %q %q pformats=%s params=[%s] rformats=%s", m.DestinationPortal, m.PreparedStatement,
			formatCodes(m.ParameterFormatCodes), strings.Join(vals, ","), formatCodes(m.ResultFormatCodes))
	case *pgproto3.Describe:
		return fmt.Sprintf("Describe %c %q", m.ObjectType, m.Name)
	case *pgproto3.Execute:
		return fmt.Sprintf("Execute %q %d", m.Portal, int32(m.MaxRows))
	case *pgproto3.Close:
		return fmt.Sprintf("Close %c %q", m.ObjectType, m.Name)
	case *pgproto3.Flush:
		return "Flush"
	case *pgproto3.Sync:
		return "Sync"
	case *pgproto3.CopyData:
		return "CopyData " + strconv.Quote(string(m.Data))
	case *pgproto3.CopyDone:
		return "CopyDone"
	case *pgproto3.CopyFail:
		return "CopyFail " + strconv.Quote(m.Message)
	}
	return fmt.Sprintf("%T", m)
}

// formatReply prints one backend message. formats are the result format codes
// of the Execute the DataRow belongs to.
func formatReply(m pgproto3.BackendMessage, formats []int16) string {
	switch m := m.(type) {
	case *pgproto3.ParseComplete:
		return "ParseComplete"
	case *pgproto3.BindComplete:
		return "BindComplete"
	case *pgproto3.CloseComplete:
		return "CloseComplete"
	case *pgproto3.NoData:
		return "NoData"
	case *pgproto3.PortalSuspended:
		return "PortalSuspended"
	case *pgproto3.EmptyQueryResponse:
		return "EmptyQueryResponse"
	case *pgproto3.ParameterDescription:
		oids := make([]string, len(m.ParameterOIDs))
		for i, o := range m.ParameterOIDs {
			oids[i] = strconv.Itoa(int(o))
		}
		return strings.TrimSpace("ParameterDescription " + strings.Join(oids, ","))
	case *pgproto3.RowDescription:
		cols := make([]string, len(m.Fields))
		for i, f := range m.Fields {
			cols[i] = fmt.Sprintf("%s:%d:%d:%d", f.Name, f.DataTypeOID, f.TypeModifier, f.Format)
			if f.TableAttributeNumber != 0 {
				cols[i] += fmt.Sprintf(":%d", f.TableAttributeNumber)
			}
		}
		return strings.TrimSpace("RowDescription " + strings.Join(cols, ","))
	case *pgproto3.DataRow:
		vals := make([]string, len(m.Values))
		for i, v := range m.Values {
			vals[i] = formatValue(v, formatOf(formats, i))
		}
		return "DataRow " + strings.Join(vals, "|")
	case *pgproto3.CopyInResponse:
		return fmt.Sprintf("CopyInResponse %d %s", m.OverallFormat, copyFormats(m.ColumnFormatCodes))
	case *pgproto3.CopyOutResponse:
		return fmt.Sprintf("CopyOutResponse %d %s", m.OverallFormat, copyFormats(m.ColumnFormatCodes))
	case *pgproto3.CopyData:
		return "CopyData " + strconv.Quote(string(m.Data))
	case *pgproto3.CopyDone:
		return "CopyDone"
	case *pgproto3.CommandComplete:
		return "CommandComplete " + string(m.CommandTag)
	case *pgproto3.NoticeResponse:
		return fmt.Sprintf("Notice %s %s %s", m.Severity, m.Code, oneLine(m.Message))
	case *pgproto3.ErrorResponse:
		pos := ""
		if m.Position != 0 {
			pos = strconv.Itoa(int(m.Position))
		}
		return fmt.Sprintf("Error %s %s %s | %s | %s | %s | %s", m.Severity, m.Code, oneLine(m.Message),
			oneLine(m.Detail), oneLine(m.Hint), oneLine(m.Where), pos)
	case *pgproto3.ParameterStatus:
		return "ParameterStatus " + m.Name + "=" + m.Value
	case *pgproto3.ReadyForQuery:
		return "Ready " + string(m.TxStatus)
	}
	return fmt.Sprintf("%T", m)
}
