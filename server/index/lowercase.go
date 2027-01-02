package index

import (
	strings "strings"
	unicode "unicode"
)

// lowercase is a text in lower case the way Rust's str::to_lowercase makes it:
// a capital sigma at the end of a word becomes the final sigma, and the
// capital I with a dot becomes two characters. Go's own ToLower does neither.
// Which characters are cased, and which are skipped when looking for the
// end of a word, come from Go's Unicode tables, so a very new character may
// differ from Rust's.
func lowercase( text string ) ( lower string ) {
	var out strings.Builder
	out.Grow( len( text ) )
	runes := []rune( text )
	for at , char := range runes {
		switch char {
		case 'Σ':
			before := casedAround( runes[ :at ] , true )
			after := casedAround( runes[ at + 1: ] , false )
			if before && after == false {
				out.WriteRune( 'ς' )
			} else {
				out.WriteRune( 'σ' )
			}
		case 'İ':
			out.WriteString( "i\u0307" )
		default:
			out.WriteRune( unicode.ToLower( char ) )
		}
	}
	lower = out.String()
	return
}

// casedAround says the first character that is not ignorable, looking back
// from the end of runes or forward from its start, is a letter with a case.
func casedAround( runes []rune , backwards bool ) ( cased bool ) {
	for step := range runes {
		char := runes[ step ]
		if backwards {
			char = runes[ len( runes ) - 1 - step ]
		}
		if isCaseIgnorable( char ) { continue }
		cased = isCased( char )
		return
	}
	return
}

func isCased( char rune ) ( result bool ) {
	result = unicode.IsUpper( char ) || unicode.IsLower( char ) || unicode.IsTitle( char ) ||
		unicode.Is( unicode.Other_Lowercase , char ) || unicode.Is( unicode.Other_Uppercase , char )
	return
}

func isCaseIgnorable( char rune ) ( result bool ) {
	switch char {
	case '\'' , '.' , ':' , '·' , '\u0387' , '\u0589' , '\u05F4' , '\u2018' , '\u2019' , '\u2024' , '\u2027' , '\uFE13' , '\uFE52' , '\uFE55' , '\uFF07' , '\uFF0E' , '\uFF1A':
		result = true
		return
	}
	result = unicode.In( char , unicode.Mn , unicode.Me , unicode.Cf , unicode.Lm , unicode.Sk )
	return
}
