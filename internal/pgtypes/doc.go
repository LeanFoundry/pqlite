// Package pgtypes holds the core PostgreSQL types: a registry keyed by OID and, for each type, the
// stored form in SQLite, text input and output, binary input and output, and the way SQLite
// compares the stored values.
//
// A value is a Datum: nil for SQL NULL, otherwise an int64, float64, string or []byte. The stored
// form of each type is the one in the type mapping matrix of the plan (section 6):
//
//	bool, int2, int4, int8, oid family, xid, cid   int64 (bool is 0 or 1; oid, xid and cid are unsigned 32-bit)
//	float4, float8                                 float64, or the string "NaN"; float4 is rounded to single precision
//	text, varchar, bpchar, name, "char"            string; bpchar is stored padded; "char" is 0 or 1 byte
//	bytea                                          []byte, never nil (nil is NULL)
//	unknown, aclitem, pg_node_tree                 string (pg_node_tree refuses input, as PostgreSQL does)
//	void                                           the string "" (void is never NULL)
//	oidvector, int2vector, arrays                  []byte, the array form below
//
// float4 and float8 columns have no declared type, so that SQLite compares an integer and a REAL
// as numbers and the TEXT 'NaN' after every number, as PostgreSQL orders NaN. -0 equals 0 in both.
//
// # Stored form of arrays and vectors
//
// An array, an oidvector or an int2vector is one BLOB. All integers in the header are big-endian.
//
//	offset  size      field
//	0       1         ndim, 0 to 6. 0 is the empty array: no dimensions, no elements.
//	1       1         flags. Bit 0 is set when a null bitmap follows the dimensions. Bits 1 to 3 are
//	                  the element class (below), 1 to 4; 0 and 5 to 7 are errors. Bits 4 to 7 are 0
//	                  (reserved; a reader rejects them).
//	2       4         element type OID, uint32
//	6       8*ndim    per dimension: size (uint32), then lower bound (int32)
//	...     (n+7)/8   null bitmap, present only when bit 0 of the flags is set. n is the product of
//	                  the sizes. Bit (i%8) of byte i/8 (least significant bit first) is set when
//	                  element i is NULL. The padding bits are 0. The bitmap is present if and only
//	                  if at least one element is NULL.
//	...               the elements that are not NULL, in row-major order (the last dimension changes
//	                  fastest), each in the element form below
//
// The element class says how the elements are written, so a reader needs no element type: the
// registry holds only the types of this package, and an array of a catalog type (an enum, a domain,
// a composite) has an OID that it does not know. The class is the Storage of the element type, as
// ElemClassOf maps it; the flags byte is class<<1, plus 1 for a null bitmap.
//
//	class  Storage      element form
//	1      INTEGER      signed varint, zigzag (encoding/binary AppendVarint)
//	2      "" or REAL   8 bytes, the IEEE 754 bits of the float64; NaN is 0x7ff8000000000000 and
//	                    reads back as the string "NaN"
//	3      TEXT         unsigned varint byte count, then the bytes
//	4      BLOB         unsigned varint byte count, then the bytes
//
// The number of elements, taken as the product of the sizes in int32, is at most 134217727
// (MaxArraySize), as in ArrayGetNItems of PostgreSQL: a size of 0 anywhere makes it 0, whatever the
// other sizes. The sum of a size and its lower bound must fit in an int32. The bytes after the last
// element are an error.
//
// EncodeArray stores an array without elements as the empty array, ndim 0, as PostgreSQL's
// array_send writes it. An oidvector and an int2vector use the same form with ndim 1, lower bound
// 0, element OID 26 or 21, class 1 and no NULLs; the size of the dimension may be 0.
//
// ArrayReader and ArrayBuilder read and write this form one element at a time; no code builds a
// list of the elements, so the working memory of a codec is the size of the blob. DecodeArray and
// EncodeArray keep a list for the small arrays that the server builds itself.
//
// This form is not ordered: SQLite compares arrays as bytes, which is not PostgreSQL's order, so
// the types are CompareKind Key: Key gives ArrayKey of the array (OidvectorKey of an oidvector), whose
// bytes compare in PostgreSQL's order.
//
// # Binary input and output
//
// Recv and Send take and give the payload of a binary value without the 4-byte length. They follow
// PostgreSQL's <type>_recv and <type>_send. A Recv error says "in bind parameter N" in PostgreSQL;
// the caller of Recv adds that context, as the type does not know N.
//
// # Names
//
// The reg* types (regclass and so on) read numbers and "-" only. A name needs the catalog; In
// returns a *NameLookup for the caller to resolve.
package pgtypes
