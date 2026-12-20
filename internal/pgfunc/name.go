package pgfunc

import "github.com/LeanFoundry/pqlite/internal/pgoid"

func init() {
	// nameeq, namene, namelt, namele, namegt, namege (name.c:148-193): namecmp of the bytes.
	registerOrder([6]int32{pgoid.F_NAMEEQ, pgoid.F_NAMENE, pgoid.F_NAMELT, pgoid.F_NAMELE, pgoid.F_NAMEGT, pgoid.F_NAMEGE}, strOrder(false))
	// nameeqtext ... namegetext and texteqname ... textgename (varlena.c:2710-2895)
	// compare the bytes of the name with those of the text, as text does.
	registerOrder([6]int32{pgoid.F_NAMEEQTEXT, pgoid.F_NAMENETEXT, pgoid.F_NAMELTTEXT, pgoid.F_NAMELETEXT, pgoid.F_NAMEGTTEXT, pgoid.F_NAMEGETEXT}, strOrder(false))
	registerOrder([6]int32{pgoid.F_TEXTEQNAME, pgoid.F_TEXTNENAME, pgoid.F_TEXTLTNAME, pgoid.F_TEXTLENAME, pgoid.F_TEXTGTNAME, pgoid.F_TEXTGENAME}, strOrder(false))
}
