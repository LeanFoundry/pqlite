package pgfmt

// The keyword tables of formatting.c (PostgreSQL 18.7, lines 140-1130). The position of a keyword in its
// table is the value of the DCH_poz / NUM_poz enum constant of the same name; the id of a keyword is the
// enum constant the code switches on, and differs from the position for the keywords that share a code
// ("dd" and "DD", "SSSSS" and "SSSS").

// Routines flags (formatting.c:98).
const (
	DCH_FLAG = 0x1 // DATE-TIME flag
	NUM_FLAG = 0x2 // NUMBER flag
	STD_FLAG = 0x4 // STANDARD flag, the jsonpath mode
)

// Node types of a FormatNode (formatting.c:162).
const (
	NODE_TYPE_END       = 1
	NODE_TYPE_ACTION    = 2
	NODE_TYPE_CHAR      = 3
	NODE_TYPE_SEPARATOR = 4
	NODE_TYPE_SPACE     = 5
)

// Suffix types (formatting.c:168).
const (
	SUFFTYPE_PREFIX  = 1
	SUFFTYPE_POSTFIX = 2
)

// Clock modes (formatting.c:171).
const (
	CLOCK_24_HOUR = 0
	CLOCK_12_HOUR = 1
)

// Suffixes, an OR of which is FormatNode.Suffix (formatting.c:569).
const (
	DCH_S_FM = 0x01
	DCH_S_TH = 0x02
	DCH_S_th = 0x04
	DCH_S_SP = 0x08
	DCH_S_TM = 0x10
)

// Suffix tests (formatting.c:579).
func S_THth(s uint8) bool { return s&DCH_S_TH != 0 || s&DCH_S_th != 0 }
func S_TH(s uint8) bool   { return s&DCH_S_TH != 0 }
func S_th(s uint8) bool   { return s&DCH_S_th != 0 }
func S_FM(s uint8) bool   { return s&DCH_S_FM != 0 }
func S_SP(s uint8) bool   { return s&DCH_S_SP != 0 }
func S_TM(s uint8) bool   { return s&DCH_S_TM != 0 }

// S_TH_TYPE is TH_UPPER for "TH" and TH_LOWER for "th" (formatting.c:582).
func S_TH_TYPE(s uint8) int {
	if s&DCH_S_TH != 0 {
		return TH_UPPER
	}
	return TH_LOWER
}

// Ordinal postfix flags (formatting.c:304).
const (
	TH_UPPER = 1
	TH_LOWER = 2
)

// FromCharDateMode is formatting.c:138: the date convention a keyword belongs to.
type FromCharDateMode int

const (
	FROM_CHAR_DATE_NONE FromCharDateMode = iota
	FROM_CHAR_DATE_GREGORIAN
	FROM_CHAR_DATE_ISOWEEK
)

// KeyWord is formatting.c:145.
type KeyWord struct {
	Name     string
	Len      int
	ID       int
	IsDigit  bool
	DateMode FromCharDateMode
}

// KeySuffix is formatting.c:123.
type KeySuffix struct {
	Name string
	Len  int
	ID   int
	Type int
}

// FormatNode is formatting.c:154. Character holds the bytes of one character for the CHAR, SEPARATOR and
// SPACE types; Key is set for ACTION.
type FormatNode struct {
	Type      uint8
	Character string
	Suffix    uint8
	Key       *KeyWord
}

// TM_SUFFIX_LEN is formatting.c:593.
const TM_SUFFIX_LEN = 2

// DCH_MAX_ITEM_SIZ is formatting.c:114: the maximal length of one node, the longest localized day name.
const DCH_MAX_ITEM_SIZ = 12

// DCH_suff is formatting.c:595.
var DCH_suff = []KeySuffix{
	{"FM", 2, DCH_S_FM, SUFFTYPE_PREFIX},
	{"fm", 2, DCH_S_FM, SUFFTYPE_PREFIX},
	{"TM", TM_SUFFIX_LEN, DCH_S_TM, SUFFTYPE_PREFIX},
	{"tm", 2, DCH_S_TM, SUFFTYPE_PREFIX},
	{"TH", 2, DCH_S_TH, SUFFTYPE_POSTFIX},
	{"th", 2, DCH_S_th, SUFFTYPE_POSTFIX},
	{"SP", 2, DCH_S_SP, SUFFTYPE_POSTFIX},
}

// DCH_poz is formatting.c:636.
const (
	DCH_A_D = iota
	DCH_A_M
	DCH_AD
	DCH_AM
	DCH_B_C
	DCH_BC
	DCH_CC
	DCH_DAY
	DCH_DDD
	DCH_DD
	DCH_DY
	DCH_Day
	DCH_Dy
	DCH_D
	DCH_FF1
	DCH_FF2
	DCH_FF3
	DCH_FF4
	DCH_FF5
	DCH_FF6
	DCH_FX
	DCH_HH24
	DCH_HH12
	DCH_HH
	DCH_IDDD
	DCH_ID
	DCH_IW
	DCH_IYYY
	DCH_IYY
	DCH_IY
	DCH_I
	DCH_J
	DCH_MI
	DCH_MM
	DCH_MONTH
	DCH_MON
	DCH_MS
	DCH_Month
	DCH_Mon
	DCH_OF
	DCH_P_M
	DCH_PM
	DCH_Q
	DCH_RM
	DCH_SSSSS
	DCH_SSSS
	DCH_SS
	DCH_TZH
	DCH_TZM
	DCH_TZ
	DCH_US
	DCH_WW
	DCH_W
	DCH_Y_YYY
	DCH_YYYY
	DCH_YYY
	DCH_YY
	DCH_Y
	DCH_a_d
	DCH_a_m
	DCH_ad
	DCH_am
	DCH_b_c
	DCH_bc
	DCH_cc
	DCH_day
	DCH_ddd
	DCH_dd
	DCH_dy
	DCH_d
	DCH_ff1
	DCH_ff2
	DCH_ff3
	DCH_ff4
	DCH_ff5
	DCH_ff6
	DCH_fx
	DCH_hh24
	DCH_hh12
	DCH_hh
	DCH_iddd
	DCH_id
	DCH_iw
	DCH_iyyy
	DCH_iyy
	DCH_iy
	DCH_i
	DCH_j
	DCH_mi
	DCH_mm
	DCH_month
	DCH_mon
	DCH_ms
	DCH_of
	DCH_p_m
	DCH_pm
	DCH_q
	DCH_rm
	DCH_sssss
	DCH_ssss
	DCH_ss
	DCH_tzh
	DCH_tzm
	DCH_tz
	DCH_us
	DCH_ww
	DCH_w
	DCH_y_yyy
	DCH_yyyy
	DCH_yyy
	DCH_yy
	DCH_y
)

// NUM_poz is formatting.c:755.
const (
	NUM_COMMA = iota
	NUM_DEC
	NUM_0
	NUM_9
	NUM_B
	NUM_C
	NUM_D
	NUM_E
	NUM_FM
	NUM_G
	NUM_L
	NUM_MI
	NUM_PL
	NUM_PR
	NUM_RN
	NUM_SG
	NUM_SP
	NUM_S
	NUM_TH
	NUM_V
	NUM_b
	NUM_c
	NUM_d
	NUM_e
	NUM_fm
	NUM_g
	NUM_l
	NUM_mi
	NUM_pl
	NUM_pr
	NUM_rn
	NUM_sg
	NUM_sp
	NUM_s
	NUM_th
	NUM_v
)

// DCH_keywords is formatting.c:802 (the keywords for date and time).
var DCH_keywords = []KeyWord{
	{"A.D.", 4, DCH_A_D, false, FROM_CHAR_DATE_NONE},
	{"A.M.", 4, DCH_A_M, false, FROM_CHAR_DATE_NONE},
	{"AD", 2, DCH_AD, false, FROM_CHAR_DATE_NONE},
	{"AM", 2, DCH_AM, false, FROM_CHAR_DATE_NONE},
	{"B.C.", 4, DCH_B_C, false, FROM_CHAR_DATE_NONE},
	{"BC", 2, DCH_BC, false, FROM_CHAR_DATE_NONE},
	{"CC", 2, DCH_CC, true, FROM_CHAR_DATE_NONE},
	{"DAY", 3, DCH_DAY, false, FROM_CHAR_DATE_NONE},
	{"DDD", 3, DCH_DDD, true, FROM_CHAR_DATE_GREGORIAN},
	{"DD", 2, DCH_DD, true, FROM_CHAR_DATE_GREGORIAN},
	{"DY", 2, DCH_DY, false, FROM_CHAR_DATE_NONE},
	{"Day", 3, DCH_Day, false, FROM_CHAR_DATE_NONE},
	{"Dy", 2, DCH_Dy, false, FROM_CHAR_DATE_NONE},
	{"D", 1, DCH_D, true, FROM_CHAR_DATE_GREGORIAN},
	{"FF1", 3, DCH_FF1, true, FROM_CHAR_DATE_NONE},
	{"FF2", 3, DCH_FF2, true, FROM_CHAR_DATE_NONE},
	{"FF3", 3, DCH_FF3, true, FROM_CHAR_DATE_NONE},
	{"FF4", 3, DCH_FF4, true, FROM_CHAR_DATE_NONE},
	{"FF5", 3, DCH_FF5, true, FROM_CHAR_DATE_NONE},
	{"FF6", 3, DCH_FF6, true, FROM_CHAR_DATE_NONE},
	{"FX", 2, DCH_FX, false, FROM_CHAR_DATE_NONE},
	{"HH24", 4, DCH_HH24, true, FROM_CHAR_DATE_NONE},
	{"HH12", 4, DCH_HH12, true, FROM_CHAR_DATE_NONE},
	{"HH", 2, DCH_HH, true, FROM_CHAR_DATE_NONE},
	{"IDDD", 4, DCH_IDDD, true, FROM_CHAR_DATE_ISOWEEK},
	{"ID", 2, DCH_ID, true, FROM_CHAR_DATE_ISOWEEK},
	{"IW", 2, DCH_IW, true, FROM_CHAR_DATE_ISOWEEK},
	{"IYYY", 4, DCH_IYYY, true, FROM_CHAR_DATE_ISOWEEK},
	{"IYY", 3, DCH_IYY, true, FROM_CHAR_DATE_ISOWEEK},
	{"IY", 2, DCH_IY, true, FROM_CHAR_DATE_ISOWEEK},
	{"I", 1, DCH_I, true, FROM_CHAR_DATE_ISOWEEK},
	{"J", 1, DCH_J, true, FROM_CHAR_DATE_NONE},
	{"MI", 2, DCH_MI, true, FROM_CHAR_DATE_NONE},
	{"MM", 2, DCH_MM, true, FROM_CHAR_DATE_GREGORIAN},
	{"MONTH", 5, DCH_MONTH, false, FROM_CHAR_DATE_GREGORIAN},
	{"MON", 3, DCH_MON, false, FROM_CHAR_DATE_GREGORIAN},
	{"MS", 2, DCH_MS, true, FROM_CHAR_DATE_NONE},
	{"Month", 5, DCH_Month, false, FROM_CHAR_DATE_GREGORIAN},
	{"Mon", 3, DCH_Mon, false, FROM_CHAR_DATE_GREGORIAN},
	{"OF", 2, DCH_OF, false, FROM_CHAR_DATE_NONE},
	{"P.M.", 4, DCH_P_M, false, FROM_CHAR_DATE_NONE},
	{"PM", 2, DCH_PM, false, FROM_CHAR_DATE_NONE},
	{"Q", 1, DCH_Q, true, FROM_CHAR_DATE_NONE},
	{"RM", 2, DCH_RM, false, FROM_CHAR_DATE_GREGORIAN},
	{"SSSSS", 5, DCH_SSSS, true, FROM_CHAR_DATE_NONE},
	{"SSSS", 4, DCH_SSSS, true, FROM_CHAR_DATE_NONE},
	{"SS", 2, DCH_SS, true, FROM_CHAR_DATE_NONE},
	{"TZH", 3, DCH_TZH, false, FROM_CHAR_DATE_NONE},
	{"TZM", 3, DCH_TZM, true, FROM_CHAR_DATE_NONE},
	{"TZ", 2, DCH_TZ, false, FROM_CHAR_DATE_NONE},
	{"US", 2, DCH_US, true, FROM_CHAR_DATE_NONE},
	{"WW", 2, DCH_WW, true, FROM_CHAR_DATE_GREGORIAN},
	{"W", 1, DCH_W, true, FROM_CHAR_DATE_GREGORIAN},
	{"Y,YYY", 5, DCH_Y_YYY, true, FROM_CHAR_DATE_GREGORIAN},
	{"YYYY", 4, DCH_YYYY, true, FROM_CHAR_DATE_GREGORIAN},
	{"YYY", 3, DCH_YYY, true, FROM_CHAR_DATE_GREGORIAN},
	{"YY", 2, DCH_YY, true, FROM_CHAR_DATE_GREGORIAN},
	{"Y", 1, DCH_Y, true, FROM_CHAR_DATE_GREGORIAN},
	{"a.d.", 4, DCH_a_d, false, FROM_CHAR_DATE_NONE},
	{"a.m.", 4, DCH_a_m, false, FROM_CHAR_DATE_NONE},
	{"ad", 2, DCH_ad, false, FROM_CHAR_DATE_NONE},
	{"am", 2, DCH_am, false, FROM_CHAR_DATE_NONE},
	{"b.c.", 4, DCH_b_c, false, FROM_CHAR_DATE_NONE},
	{"bc", 2, DCH_bc, false, FROM_CHAR_DATE_NONE},
	{"cc", 2, DCH_CC, true, FROM_CHAR_DATE_NONE},
	{"day", 3, DCH_day, false, FROM_CHAR_DATE_NONE},
	{"ddd", 3, DCH_DDD, true, FROM_CHAR_DATE_GREGORIAN},
	{"dd", 2, DCH_DD, true, FROM_CHAR_DATE_GREGORIAN},
	{"dy", 2, DCH_dy, false, FROM_CHAR_DATE_NONE},
	{"d", 1, DCH_D, true, FROM_CHAR_DATE_GREGORIAN},
	{"ff1", 3, DCH_FF1, true, FROM_CHAR_DATE_NONE},
	{"ff2", 3, DCH_FF2, true, FROM_CHAR_DATE_NONE},
	{"ff3", 3, DCH_FF3, true, FROM_CHAR_DATE_NONE},
	{"ff4", 3, DCH_FF4, true, FROM_CHAR_DATE_NONE},
	{"ff5", 3, DCH_FF5, true, FROM_CHAR_DATE_NONE},
	{"ff6", 3, DCH_FF6, true, FROM_CHAR_DATE_NONE},
	{"fx", 2, DCH_FX, false, FROM_CHAR_DATE_NONE},
	{"hh24", 4, DCH_HH24, true, FROM_CHAR_DATE_NONE},
	{"hh12", 4, DCH_HH12, true, FROM_CHAR_DATE_NONE},
	{"hh", 2, DCH_HH, true, FROM_CHAR_DATE_NONE},
	{"iddd", 4, DCH_IDDD, true, FROM_CHAR_DATE_ISOWEEK},
	{"id", 2, DCH_ID, true, FROM_CHAR_DATE_ISOWEEK},
	{"iw", 2, DCH_IW, true, FROM_CHAR_DATE_ISOWEEK},
	{"iyyy", 4, DCH_IYYY, true, FROM_CHAR_DATE_ISOWEEK},
	{"iyy", 3, DCH_IYY, true, FROM_CHAR_DATE_ISOWEEK},
	{"iy", 2, DCH_IY, true, FROM_CHAR_DATE_ISOWEEK},
	{"i", 1, DCH_I, true, FROM_CHAR_DATE_ISOWEEK},
	{"j", 1, DCH_J, true, FROM_CHAR_DATE_NONE},
	{"mi", 2, DCH_MI, true, FROM_CHAR_DATE_NONE},
	{"mm", 2, DCH_MM, true, FROM_CHAR_DATE_GREGORIAN},
	{"month", 5, DCH_month, false, FROM_CHAR_DATE_GREGORIAN},
	{"mon", 3, DCH_mon, false, FROM_CHAR_DATE_GREGORIAN},
	{"ms", 2, DCH_MS, true, FROM_CHAR_DATE_NONE},
	{"of", 2, DCH_OF, false, FROM_CHAR_DATE_NONE},
	{"p.m.", 4, DCH_p_m, false, FROM_CHAR_DATE_NONE},
	{"pm", 2, DCH_pm, false, FROM_CHAR_DATE_NONE},
	{"q", 1, DCH_Q, true, FROM_CHAR_DATE_NONE},
	{"rm", 2, DCH_rm, false, FROM_CHAR_DATE_GREGORIAN},
	{"sssss", 5, DCH_SSSS, true, FROM_CHAR_DATE_NONE},
	{"ssss", 4, DCH_SSSS, true, FROM_CHAR_DATE_NONE},
	{"ss", 2, DCH_SS, true, FROM_CHAR_DATE_NONE},
	{"tzh", 3, DCH_TZH, false, FROM_CHAR_DATE_NONE},
	{"tzm", 3, DCH_TZM, true, FROM_CHAR_DATE_NONE},
	{"tz", 2, DCH_tz, false, FROM_CHAR_DATE_NONE},
	{"us", 2, DCH_US, true, FROM_CHAR_DATE_NONE},
	{"ww", 2, DCH_WW, true, FROM_CHAR_DATE_GREGORIAN},
	{"w", 1, DCH_W, true, FROM_CHAR_DATE_GREGORIAN},
	{"y,yyy", 5, DCH_Y_YYY, true, FROM_CHAR_DATE_GREGORIAN},
	{"yyyy", 4, DCH_YYYY, true, FROM_CHAR_DATE_GREGORIAN},
	{"yyy", 3, DCH_YYY, true, FROM_CHAR_DATE_GREGORIAN},
	{"yy", 2, DCH_YY, true, FROM_CHAR_DATE_GREGORIAN},
	{"y", 1, DCH_Y, true, FROM_CHAR_DATE_GREGORIAN},
}

// NUM_keywords is formatting.c:927 (the keywords for numbers); IsDigit and DateMode are not used.
var NUM_keywords = []KeyWord{
	{",", 1, NUM_COMMA, false, FROM_CHAR_DATE_NONE},
	{".", 1, NUM_DEC, false, FROM_CHAR_DATE_NONE},
	{"0", 1, NUM_0, false, FROM_CHAR_DATE_NONE},
	{"9", 1, NUM_9, false, FROM_CHAR_DATE_NONE},
	{"B", 1, NUM_B, false, FROM_CHAR_DATE_NONE},
	{"C", 1, NUM_C, false, FROM_CHAR_DATE_NONE},
	{"D", 1, NUM_D, false, FROM_CHAR_DATE_NONE},
	{"EEEE", 4, NUM_E, false, FROM_CHAR_DATE_NONE},
	{"FM", 2, NUM_FM, false, FROM_CHAR_DATE_NONE},
	{"G", 1, NUM_G, false, FROM_CHAR_DATE_NONE},
	{"L", 1, NUM_L, false, FROM_CHAR_DATE_NONE},
	{"MI", 2, NUM_MI, false, FROM_CHAR_DATE_NONE},
	{"PL", 2, NUM_PL, false, FROM_CHAR_DATE_NONE},
	{"PR", 2, NUM_PR, false, FROM_CHAR_DATE_NONE},
	{"RN", 2, NUM_RN, false, FROM_CHAR_DATE_NONE},
	{"SG", 2, NUM_SG, false, FROM_CHAR_DATE_NONE},
	{"SP", 2, NUM_SP, false, FROM_CHAR_DATE_NONE},
	{"S", 1, NUM_S, false, FROM_CHAR_DATE_NONE},
	{"TH", 2, NUM_TH, false, FROM_CHAR_DATE_NONE},
	{"V", 1, NUM_V, false, FROM_CHAR_DATE_NONE},
	{"b", 1, NUM_B, false, FROM_CHAR_DATE_NONE},
	{"c", 1, NUM_C, false, FROM_CHAR_DATE_NONE},
	{"d", 1, NUM_D, false, FROM_CHAR_DATE_NONE},
	{"eeee", 4, NUM_E, false, FROM_CHAR_DATE_NONE},
	{"fm", 2, NUM_FM, false, FROM_CHAR_DATE_NONE},
	{"g", 1, NUM_G, false, FROM_CHAR_DATE_NONE},
	{"l", 1, NUM_L, false, FROM_CHAR_DATE_NONE},
	{"mi", 2, NUM_MI, false, FROM_CHAR_DATE_NONE},
	{"pl", 2, NUM_PL, false, FROM_CHAR_DATE_NONE},
	{"pr", 2, NUM_PR, false, FROM_CHAR_DATE_NONE},
	{"rn", 2, NUM_rn, false, FROM_CHAR_DATE_NONE},
	{"sg", 2, NUM_SG, false, FROM_CHAR_DATE_NONE},
	{"sp", 2, NUM_SP, false, FROM_CHAR_DATE_NONE},
	{"s", 1, NUM_S, false, FROM_CHAR_DATE_NONE},
	{"th", 2, NUM_th, false, FROM_CHAR_DATE_NONE},
	{"v", 1, NUM_V, false, FROM_CHAR_DATE_NONE},
}

// KeyWord_INDEX_SIZE is formatting.c:107.
const KeyWord_INDEX_SIZE = '~' - ' '

// DCH_index and NUM_index are formatting.c:975 and 999: for each ASCII character from ' ' to '~', the position
// of the first keyword that starts with it, or -1. C writes the tables out by hand; here they are derived
// from the keyword tables, which gives the same values (TestKeywordIndex checks them).
var (
	DCH_index = buildIndex(DCH_keywords)
	NUM_index = buildIndex(NUM_keywords)
)

func buildIndex(kw []KeyWord) *[KeyWord_INDEX_SIZE]int {
	var idx [KeyWord_INDEX_SIZE]int
	for i := range idx {
		idx[i] = -1
	}
	for pos := len(kw) - 1; pos >= 0; pos-- {
		idx[kw[pos].Name[0]-' '] = pos
	}
	return &idx
}

// Name tables (formatting.c:179-298, and months and days from datetime.c). The English names are all the C
// locale has (D4 of the plan).
var (
	months_full = []string{"January", "February", "March", "April", "May", "June", "July",
		"August", "September", "October", "November", "December"}
	months     = []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	days       = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
	days_short = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

	// AD and BC for seq_search: a match for AD has an even index, one for BC an odd one.
	adbc_strings      = []string{"ad", "bc", "AD", "BC"}
	adbc_strings_long = []string{"a.d.", "b.c.", "A.D.", "B.C."}

	// AM and PM for seq_search: a match for AM has an even index, one for PM an odd one.
	ampm_strings      = []string{"am", "pm", "AM", "PM"}
	ampm_strings_long = []string{"a.m.", "p.m.", "A.M.", "P.M."}

	// Months in Roman numerals, in reverse order for seq_search: "VIII" must win over "V".
	rm_months_upper = []string{"XII", "XI", "X", "IX", "VIII", "VII", "VI", "V", "IV", "III", "II", "I"}
	rm_months_lower = []string{"xii", "xi", "x", "ix", "viii", "vii", "vi", "v", "iv", "iii", "ii", "i"}

	// Roman numerals.
	rm1   = []string{"I", "II", "III", "IV", "V", "VI", "VII", "VIII", "IX"}
	rm10  = []string{"X", "XX", "XXX", "XL", "L", "LX", "LXX", "LXXX", "XC"}
	rm100 = []string{"C", "CC", "CCC", "CD", "D", "DC", "DCC", "DCCC", "CM"}

	// Ordinal postfixes.
	numTH = []string{"ST", "ND", "RD", "TH"}
	numth = []string{"st", "nd", "rd", "th"}
)
