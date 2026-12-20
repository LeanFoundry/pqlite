package testdb

import "github.com/LeanFoundry/pqlite/internal/pgerr"

// NoSequences is embedded in a fake pgfunc.SessionInfo that has no sequences: the four sequence
// methods, TextRegClass and the catalog functions of the client (descriptions, serial sequences and reg* names) fail. It also has no temp schema: MyTempSchema is 0, and no schema is another session's.
type NoSequences struct{}

func errNoSequences() error {
	return pgerr.New(pgerr.FeatureNotSupported, "sequences are not available in this test")
}

func (NoSequences) NextVal(uint32) (int64, error)                { return 0, errNoSequences() }
func (NoSequences) CurrVal(uint32) (int64, error)                { return 0, errNoSequences() }
func (NoSequences) LastVal() (int64, error)                      { return 0, errNoSequences() }
func (NoSequences) SetVal(uint32, int64, bool) (int64, error)    { return 0, errNoSequences() }
func (NoSequences) TextRegClass(string) (uint32, error)          { return 0, errNoSequences() }
func (NoSequences) MyTempSchema() (uint32, error)                { return 0, nil }
func (NoSequences) IsOtherTempSchema(uint32) (bool, error)       { return false, nil }
func (NoSequences) InRecovery() bool                             { return false }
func (NoSequences) Promote(bool, int) (bool, error)              { return false, errNoCatalog() }
func (NoSequences) BinaryCoercible(uint32, uint32) (bool, error) { return false, nil }
func (NoSequences) FormatType(uint32, int32, bool) (string, error) {
	return "", pgerr.New(pgerr.FeatureNotSupported, "format_type is not available in this test")
}
func (NoSequences) ParseTypeString(string) (uint32, int32, error) {
	return 0, 0, pgerr.New(pgerr.FeatureNotSupported, "parseTypeString is not available in this test")
}
func (NoSequences) DomainConstrained(uint32) (bool, error) { return false, nil }
func (NoSequences) TypeSchemaName(uint32) (string, string, error) {
	return "", "", pgerr.New(pgerr.FeatureNotSupported, "type names are not available in this test")
}
func (NoSequences) RegNameValid(uint32, string) (bool, error) {
	return false, pgerr.New(pgerr.FeatureNotSupported, "reg* names are not available in this test")
}
func (NoSequences) CurrentSchemas(bool) ([]string, error) {
	return nil, pgerr.New(pgerr.FeatureNotSupported, "current_schemas is not available in this test")
}
func (NoSequences) CatalogClass(string) (uint32, error) { return 0, errNoCatalog() }
func (NoSequences) Description(uint32, uint32, int32) (string, bool, error) {
	return "", false, errNoCatalog()
}
func (NoSequences) SharedDescription(uint32, uint32) (string, bool, error) {
	return "", false, errNoCatalog()
}
func (NoSequences) SerialSequence(string, string) (string, bool, error) {
	return "", false, errNoCatalog()
}
func (NoSequences) RegIn(uint32, string, bool) (uint32, bool, error) { return 0, false, errNoCatalog() }
func (NoSequences) RegOut(uint32, uint32) (string, bool, error)      { return "", false, errNoCatalog() }
func (NoSequences) ObjectVisible(string, uint32) (bool, bool, error) {
	return false, false, errNoCatalog()
}

func (NoSequences) RoleName(uint32) (string, bool, error) { return "", false, errNoCatalog() }

func errNoCatalog() error {
	return pgerr.New(pgerr.FeatureNotSupported, "the catalog functions of the client are not available in this test")
}
