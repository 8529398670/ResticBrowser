// Package names keeps file names as text. A Unix name can be any bytes; the
// ones that are not UTF-8 are kept as characters from the end of a private-use
// plane, so a path can be shown, sent and asked for again without losing which
// file it is.
package names

import (
	strings "strings"
	utf8 "unicode/utf8"
)

const first = 0x10FF00

// ToText is a name as text. name holds the raw bytes of the file name.
func ToText( name string ) ( text string ) {
	if utf8.ValidString( name ) {
		text = name
		return
	}
	var out strings.Builder
	for len( name ) > 0 {
		char , size := utf8.DecodeRuneInString( name )
		if char == utf8.RuneError && size == 1 {
			out.WriteRune( first + rune( name[ 0 ] ) )
		} else {
			out.WriteString( name[ :size ] )
		}
		name = name[ size: ]
	}
	text = out.String()
	return
}

// ToOS is ToText undone: the raw bytes of the file name.
func ToOS( text string ) ( name string ) {
	var out strings.Builder
	for _ , char := range text {
		if char >= first && char <= first + 0xFF {
			out.WriteByte( byte( char - first ) )
		} else {
			out.WriteRune( char )
		}
	}
	name = out.String()
	return
}
