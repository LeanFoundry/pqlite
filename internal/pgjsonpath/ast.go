// Package pgjsonpath is the jsonpath type of PostgreSQL 18.7: the scanner and parser of jsonpath_scan.l and
// jsonpath_gram.y into a tree of items, the checks that jsonpath.c makes when it flattens the tree, and the printer of
// jsonpath_out.
//
// The binary form of jsonpath.c is not built: pqlite stores the text that jsonpath_out prints, and a function that
// runs a path parses it again.
package pgjsonpath

import "github.com/LeanFoundry/pqlite/internal/pgnum"

// ItemType is JsonPathItemType (jsonpath.h): the kind of an item of the path.
type ItemType uint8

// The items, in the order of the enum (jbvNull, jbvString, jbvNumeric and jbvBool come first).
const (
	Null           ItemType = iota // null literal
	String                         // string literal
	Numeric                        // numeric literal
	Bool                           // true or false
	And                            // predicate && predicate
	Or                             // predicate || predicate
	Not                            // ! predicate
	IsUnknown                      // (predicate) is unknown
	Equal                          // expr == expr
	NotEqual                       // expr != expr
	Less                           // expr < expr
	Greater                        // expr > expr
	LessOrEqual                    // expr <= expr
	GreaterOrEqual                 // expr >= expr
	Add                            // expr + expr
	Sub                            // expr - expr
	Mul                            // expr * expr
	Div                            // expr / expr
	Mod                            // expr % expr
	Plus                           // + expr
	Minus                          // - expr
	AnyArray                       // [*]
	AnyKey                         // .*
	IndexArray                     // [subscript, ...]
	Any                            // .**
	Key                            // .key
	Current                        // @
	Root                           // $
	Variable                       // $variable
	Filter                         // ? (predicate)
	Exists                         // exists (expr)
	TypeMethod                     // .type()
	Size                           // .size()
	Abs                            // .abs()
	Floor                          // .floor()
	Ceiling                        // .ceiling()
	Double                         // .double()
	Datetime                       // .datetime()
	KeyValue                       // .keyvalue()
	Subscript                      // array subscript; it exists only while a path is parsed
	Last                           // last
	StartsWith                     // expr starts with expr
	LikeRegex                      // expr like_regex pattern flag flags
	Bigint                         // .bigint()
	Boolean                        // .boolean()
	Date                           // .date()
	Decimal                        // .decimal()
	Integer                        // .integer()
	Number                         // .number()
	StringMethod                   // .string()
	Time                           // .time()
	TimeTz                         // .time_tz()
	Timestamp                      // .timestamp()
	TimestampTz                    // .timestamp_tz()
)

// The flags of like_regex (JSP_REGEX_*), the XQuery regex mode flags.
const (
	RegexIcase  = 0x01 // i, case insensitive
	RegexDotall = 0x02 // s, dot matches newline
	RegexMline  = 0x04 // m, ^ and $ match at newlines
	RegexWspace = 0x08 // x, ignore white space in the pattern
	RegexQuote  = 0x10 // q, no special characters
)

// AnyMax is the bound of .** that is "last" (PG_UINT32_MAX).
const AnyMax = ^uint32(0)

// Item is a node of the parsed path (JsonPathParseItem). Items that follow each other in a path (the accessors
// after a primary) are chained by Next; the operands of an operator are subtrees.
type Item struct {
	Type ItemType
	Next *Item

	// Left and Right are the operands of a binary operator and of .decimal(). Left alone is the operand of a unary
	// operator, of a filter and of exists, the argument of .datetime() and the other time methods (nil without one),
	// and the operand that like_regex is applied to.
	Left, Right *Item

	Str      string    // the text of a String, Variable or Key; the pattern of a LikeRegex
	Num      pgnum.Var // the value of a Numeric
	Bool     bool      // the value of a Bool
	Elems    []Elem    // the subscripts of an IndexArray
	AnyFirst uint32    // the bounds of an Any, AnyMax for "last"
	AnyLast  uint32
	Flags    uint32 // the flags of a LikeRegex: RegexIcase...
}

// Elem is a subscript of an array accessor: From, or From to To.
type Elem struct{ From, To *Item }

// Path is a parsed jsonpath: the mode (lax, the default, or strict) and the expression.
type Path struct {
	Lax  bool
	Expr *Item
}
