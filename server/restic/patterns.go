package restic

// Patterns as restic takes them, matched the way the Rust server matched them
// with the globset crate and literal_separator( true ): * and ? do not cross
// a /, **/ at the start and /** at the end and /**/ inside reach any depth,
// [a-z] and [!a] are classes, {a,b} are alternatives that may be nested, and
// a backslash makes the next character plain. Each pattern becomes a Go
// regexp, which never backtracks, so a long name cannot make matching slow.
//
// The regexps read the bytes of a name: every byte is turned into the rune of
// the same number first, as globset's regexes are made for bytes too. A name
// that is not UTF-8 is matched as names.ToText wrote it.

import (
	fmt "fmt"
	regexp "regexp"
	strings "strings"
	utf8 "unicode/utf8"

	refusal "resticbrowser/server/refusal"
)

// The most alternatives inside alternatives.
const mostNestedAlternates = 100

const (
	globLiteral = iota
	globAny
	globZeroOrMore
	globRecursivePrefix
	globRecursiveSuffix
	globRecursiveZeroOrMore
	globClass
	globAlternates
)

type globToken struct {
	kind    int
	char    rune
	negated bool
	ranges  [][2]rune
	// alternates are the branches of {a,b}.
	alternates [][]globToken
}

// globParser reads one pattern the way globset's parser does.
type globParser struct {
	glob  string
	runes []rune
	at    int
	// stack marks the index in branches where each alternation started.
	stack []int
	// branches are the active alternation branches. Tokens go to the last one.
	branches [][]globToken
	// prev and cur are the previous and current character, -1 for none.
	prev rune
	cur  rune
}

func globError( glob string , reason string ) ( err error ) {
	err = fmt.Errorf( "error parsing glob '%s': %s" , glob , reason )
	return
}

func isSeparator( char rune ) ( result bool ) {
	result = char == '/'
	return
}

func ( parser *globParser ) bump() ( char rune ) {
	parser.prev = parser.cur
	if parser.at < len( parser.runes ) {
		parser.cur = parser.runes[ parser.at ]
		parser.at++
	} else {
		parser.cur = -1
	}
	char = parser.cur
	return
}

func ( parser *globParser ) peek() ( char rune ) {
	char = -1
	if parser.at < len( parser.runes ) { char = parser.runes[ parser.at ] }
	return
}

func ( parser *globParser ) push( token globToken ) {
	last := len( parser.branches ) - 1
	parser.branches[ last ] = append( parser.branches[ last ] , token )
}

func ( parser *globParser ) pop() ( token globToken ) {
	last := len( parser.branches ) - 1
	at := len( parser.branches[ last ] ) - 1
	token = parser.branches[ last ][ at ]
	parser.branches[ last ] = parser.branches[ last ][ :at ]
	return
}

func ( parser *globParser ) haveTokens() ( result bool ) {
	result = len( parser.branches[ len( parser.branches ) - 1 ] ) > 0
	return
}

func ( parser *globParser ) parse() ( err error ) {
	for {
		char := parser.bump()
		if char == -1 { return }
		switch char {
		case '?':
			parser.push( globToken{ kind: globAny } )
		case '*':
			parser.parseStar()
		case '[':
			err = parser.parseClass()
		case '{':
			if len( parser.stack ) >= mostNestedAlternates {
				err = globError( parser.glob , "too many nested alternate groups" )
			} else {
				parser.stack = append( parser.stack , len( parser.branches ) )
				parser.branches = append( parser.branches , nil )
			}
		case '}':
			if len( parser.stack ) == 0 {
				err = globError( parser.glob , "unopened alternate group; missing '{' (maybe escape '}' with '[}]'?)" )
			} else {
				start := parser.stack[ len( parser.stack ) - 1 ]
				parser.stack = parser.stack[ :len( parser.stack ) - 1 ]
				alternates := append( [][]globToken{} , parser.branches[ start: ]... )
				parser.branches = parser.branches[ :start ]
				parser.push( globToken{ kind: globAlternates , alternates: alternates } )
			}
		case ',':
			// Outside an alternation a comma is plain.
			if len( parser.stack ) == 0 {
				parser.push( globToken{ kind: globLiteral , char: ',' } )
			} else {
				parser.branches = append( parser.branches , nil )
			}
		case '\\':
			next := parser.bump()
			if next == -1 {
				err = globError( parser.glob , "dangling '\\'" )
			} else {
				parser.push( globToken{ kind: globLiteral , char: next } )
			}
		default:
			parser.push( globToken{ kind: globLiteral , char: char } )
		}
		if err != nil { return }
	}
}

func ( parser *globParser ) parseStar() {
	prev := parser.prev
	if parser.peek() != '*' {
		parser.push( globToken{ kind: globZeroOrMore } )
		return
	}
	parser.bump()
	if parser.haveTokens() == false {
		next := parser.peek()
		if next != -1 && isSeparator( next ) == false {
			parser.push( globToken{ kind: globZeroOrMore } )
			parser.push( globToken{ kind: globZeroOrMore } )
		} else {
			parser.push( globToken{ kind: globRecursivePrefix } )
			parser.bump()
		}
		return
	}
	if prev == -1 || isSeparator( prev ) == false {
		if len( parser.branches ) <= 1 || ( prev != ',' && prev != '{' ) {
			parser.push( globToken{ kind: globZeroOrMore } )
			parser.push( globToken{ kind: globZeroOrMore } )
			return
		}
	}
	var is_suffix bool
	next := parser.peek()
	switch {
	case next == -1:
		parser.bump()
		is_suffix = true
	case ( next == ',' || next == '}' ) && len( parser.branches ) >= 2:
		is_suffix = true
	case isSeparator( next ):
		parser.bump()
		is_suffix = false
	default:
		parser.push( globToken{ kind: globZeroOrMore } )
		parser.push( globToken{ kind: globZeroOrMore } )
		return
	}
	popped := parser.pop()
	switch {
	case popped.kind == globRecursivePrefix:
		parser.push( globToken{ kind: globRecursivePrefix } )
	case popped.kind == globRecursiveSuffix:
		parser.push( globToken{ kind: globRecursiveSuffix } )
	case is_suffix:
		parser.push( globToken{ kind: globRecursiveSuffix } )
	default:
		parser.push( globToken{ kind: globRecursiveZeroOrMore } )
	}
}

var posixClasses = map[string][][2]rune{
	"alnum":  { { '0' , '9' } , { 'A' , 'Z' } , { 'a' , 'z' } },
	"alpha":  { { 'A' , 'Z' } , { 'a' , 'z' } },
	"blank":  { { '\t' , '\t' } , { ' ' , ' ' } },
	"cntrl":  { { 0 , 0x1f } , { 0x7f , 0x7f } },
	"digit":  { { '0' , '9' } },
	"graph":  { { '!' , '~' } },
	"lower":  { { 'a' , 'z' } },
	"print":  { { ' ' , '~' } },
	"punct":  { { '!' , '/' } , { ':' , '@' } , { '[' , '`' } , { '{' , '~' } },
	"space":  { { '\t' , '\r' } , { ' ' , ' ' } },
	"upper":  { { 'A' , 'Z' } },
	"xdigit": { { '0' , '9' } , { 'A' , 'F' } , { 'a' , 'f' } },
}

// parsePosixClass reads [:name:] after a [ inside a class. Nothing is taken
// when it is not one.
func ( parser *globParser ) parsePosixClass() ( ranges [][2]rune , ok bool ) {
	saved_at , saved_prev , saved_cur := parser.at , parser.prev , parser.cur
	parser.bump()
	name := ""
	for {
		char := parser.bump()
		if char == ':' && parser.peek() == ']' {
			parser.bump()
			ranges , ok = posixClasses[ name ]
			return
		}
		if char >= 'a' && char <= 'z' && len( name ) < 8 {
			name += string( char )
			continue
		}
		parser.at , parser.prev , parser.cur = saved_at , saved_prev , saved_cur
		return
	}
}

func ( parser *globParser ) parseClass() ( err error ) {
	var ranges [][2]rune
	negated := false
	if next := parser.peek(); next == '!' || next == '^' {
		parser.bump()
		negated = true
	}
	first , in_range := true , false
	addToLast := func( add rune ) ( err error ) {
		last := &ranges[ len( ranges ) - 1 ]
		last[ 1 ] = add
		if last[ 1 ] < last[ 0 ] {
			err = globError( parser.glob , fmt.Sprintf( "invalid range; '%c' > '%c'" , last[ 0 ] , last[ 1 ] ) )
		}
		return
	}
	for {
		char := parser.bump()
		if char == -1 {
			err = globError( parser.glob , "unclosed character class; missing ']'" )
			return
		}
		switch {
		case char == ']':
			if first {
				ranges = append( ranges , [2]rune{ ']' , ']' } )
			} else {
				if in_range { ranges = append( ranges , [2]rune{ '-' , '-' } ) }
				parser.push( globToken{ kind: globClass , negated: negated , ranges: ranges } )
				return
			}
		case char == '-':
			switch {
			case first:
				ranges = append( ranges , [2]rune{ '-' , '-' } )
			case in_range:
				if err = addToLast( '-' ); err != nil { return }
				in_range = false
			default:
				in_range = true
			}
		case char == '[' && in_range == false && parser.peek() == ':':
			if found , ok := parser.parsePosixClass(); ok {
				ranges = append( ranges , found... )
			} else {
				ranges = append( ranges , [2]rune{ '[' , '[' } )
			}
			in_range = false
		default:
			if in_range {
				if err = addToLast( char ); err != nil { return }
			} else {
				ranges = append( ranges , [2]rune{ char , char } )
			}
			in_range = false
		}
		first = false
	}
}

// globBytes is a character as the bytes of its UTF-8, each as a regexp escape.
func globBytes( char rune ) ( text string ) {
	var buffer [ utf8.UTFMax ]byte
	size := utf8.EncodeRune( buffer[ : ] , char )
	for _ , one := range buffer[ :size ] { text += fmt.Sprintf( `\x{%02x}` , one ) }
	return
}

func globRegex( tokens []globToken , out *strings.Builder ) {
	for _ , token := range tokens {
		switch token.kind {
		case globLiteral:
			out.WriteString( globBytes( token.char ) )
		case globAny:
			out.WriteString( "[^/]" )
		case globZeroOrMore:
			out.WriteString( "[^/]*" )
		case globRecursivePrefix:
			out.WriteString( "(?:/?|.*/)" )
		case globRecursiveSuffix:
			out.WriteString( "/.*" )
		case globRecursiveZeroOrMore:
			out.WriteString( "(?:/|/.*/)" )
		case globClass:
			ranges := token.ranges
			if token.negated == false {
				// A class never matches the separator.
				filtered := [][2]rune{}
				for _ , one := range ranges {
					switch {
					case one[ 0 ] > '/' || one[ 1 ] < '/':
						filtered = append( filtered , one )
					case one[ 0 ] == '/' && one[ 1 ] == '/':
					case one[ 0 ] == '/' && one[ 1 ] > '/':
						filtered = append( filtered , [2]rune{ '0' , one[ 1 ] } )
					case one[ 0 ] < '/' && one[ 1 ] == '/':
						filtered = append( filtered , [2]rune{ one[ 0 ] , '.' } )
					case one[ 0 ] < '/' && one[ 1 ] > '/':
						filtered = append( filtered , [2]rune{ one[ 0 ] , '.' } , [2]rune{ '0' , one[ 1 ] } )
					}
				}
				ranges = filtered
			}
			if len( ranges ) == 0 {
				out.WriteString( `[^\s\S]` )
				break
			}
			out.WriteString( "[" )
			if token.negated { out.WriteString( "^/" ) }
			for _ , one := range ranges {
				if one[ 0 ] == one[ 1 ] {
					out.WriteString( globBytes( one[ 0 ] ) )
				} else {
					out.WriteString( globBytes( one[ 0 ] ) + "-" + globBytes( one[ 1 ] ) )
				}
			}
			out.WriteString( "]" )
		case globAlternates:
			parts := []string{}
			for _ , branch := range token.alternates {
				var part strings.Builder
				globRegex( branch , &part )
				// An empty alternative is left out.
				if part.Len() > 0 { parts = append( parts , part.String() ) }
			}
			if len( parts ) > 0 { out.WriteString( "(?:" + strings.Join( parts , "|" ) + ")" ) }
		}
	}
}

// globCompile is the regexp source of one pattern, which has to match all of
// a name. A . reaches every byte: globset's own shortcuts for names and
// extensions do as well.
func globCompile( glob string ) ( source string , tokens []globToken , err error ) {
	parser := globParser{ glob: glob , runes: []rune( glob ) , prev: -1 , cur: -1 , branches: [][]globToken{ nil } }
	if err = parser.parse(); err != nil { return }
	if len( parser.branches ) > 1 {
		err = globError( glob , "unclosed alternate group; missing '}' (maybe escape '{' with '[{]'?)" )
		return
	}
	tokens = parser.branches[ 0 ]
	if len( tokens ) == 1 && tokens[ 0 ].kind == globRecursivePrefix {
		source = "^.*$"
		return
	}
	var out strings.Builder
	out.WriteString( "^" )
	globRegex( tokens , &out )
	out.WriteString( "$" )
	source = out.String()
	return
}

// GlobSet is the patterns of a list, as restic's --exclude takes them.
type GlobSet struct {
	// each is the regexp of every pattern, in the order of the list.
	each []*regexp.Regexp
	fast globFast
}

// globFast asks the questions the usual patterns come to without a regexp, as
// globset does: most patterns are a name, an extension or a folder, and the
// junk list has hundreds of them. A test holds each way to the regexps.
type globFast struct {
	// everything is set when a pattern fits any path.
	everything bool
	// whole are the paths a pattern names in full.
	whole map[string]bool
	// tails are patterns of the form **/a/b, by the last name of the literal.
	tails map[string][]string
	// extensions are those of **/*.ext, with the dot.
	extensions map[string]bool
	// prefixes are those of a/b/**, with the slash.
	prefixes []string
	// names is the patterns that fit the last name of a path, as one regexp.
	names *regexp.Regexp
	nameSources []string
	// others are read with a regexp for the whole path, after a look for a piece of it that has to be there.
	others []globOther
}

type globOther struct {
	need string
	re   *regexp.Regexp
}

// globLiteralOf is what the tokens spell when they are all literal.
func globLiteralOf( tokens []globToken ) ( text string , ok bool ) {
	var out strings.Builder
	for _ , token := range tokens {
		if token.kind != globLiteral { return }
		out.WriteRune( token.char )
	}
	text , ok = out.String() , true
	return
}

// globLongest is the longest run of plain characters of the pattern, which
// every path it fits has.
func globLongest( tokens []globToken ) ( longest string ) {
	var run strings.Builder
	end := func() {
		if run.Len() > len( longest ) { longest = run.String() }
		run.Reset()
	}
	for _ , token := range tokens {
		if token.kind == globLiteral { run.WriteRune( token.char ) } else { end() }
	}
	end()
	return
}

// add sorts one pattern into the quickest way that reads it.
func ( fast *globFast ) add( tokens []globToken , source string , compiled *regexp.Regexp ) {
	if len( tokens ) == 1 && tokens[ 0 ].kind == globRecursivePrefix {
		fast.everything = true
		return
	}
	if text , ok := globLiteralOf( tokens ); ok && text != "" {
		fast.whole[ text ] = true
		return
	}
	if len( tokens ) > 1 && tokens[ 0 ].kind == globRecursivePrefix {
		rest := tokens[ 1: ]
		if text , ok := globLiteralOf( rest ); ok {
			last := text[ strings.LastIndex( text , "/" ) + 1: ]
			fast.tails[ last ] = append( fast.tails[ last ] , text )
			return
		}
		if len( rest ) >= 2 && rest[ 0 ].kind == globZeroOrMore && rest[ 1 ].kind == globLiteral && rest[ 1 ].char == '.' {
			if text , ok := globLiteralOf( rest[ 1: ] ); ok && strings.Count( text , "." ) == 1 && strings.Contains( text , "/" ) == false {
				fast.extensions[ text ] = true
				return
			}
		}
		onlyName := true
		for _ , token := range rest {
			switch token.kind {
			case globAny , globZeroOrMore , globClass:
			case globLiteral:
				if token.char == '/' { onlyName = false }
			default:
				onlyName = false
			}
		}
		if onlyName {
			fast.nameSources = append( fast.nameSources , source )
			return
		}
	}
	if last := len( tokens ) - 1; last > 0 && tokens[ last ].kind == globRecursiveSuffix {
		if text , ok := globLiteralOf( tokens[ :last ] ); ok {
			fast.prefixes = append( fast.prefixes , text + "/" )
			return
		}
	}
	fast.others = append( fast.others , globOther{ need: globLongest( tokens ) , re: compiled } )
}

// Patterns reads patterns as restic takes them: one without a / is for a name
// at any depth, one that begins with / counts from the top.
func Patterns( lines []string ) ( set *GlobSet , err error ) {
	set = &GlobSet{ fast: globFast{ whole: map[string]bool{} , tails: map[string][]string{} , extensions: map[string]bool{} } }
	for _ , line := range lines {
		line = strings.TrimRight( line , "/" )
		pattern := "**/" + line
		if rest , has := strings.CutPrefix( line , "/" ); has { pattern = rest }
		source , tokens , made := globCompile( pattern )
		if made != nil || utf8.ValidString( pattern ) == false {
			set = nil
			err = refusal.InvalidField( "excludes" , "%s is not a pattern that can be read" , line )
			return
		}
		compiled , failed := regexp.Compile( "(?s)" + source )
		if failed != nil {
			set = nil
			err = fmt.Errorf( "the pattern %s could not be compiled: %w" , line , failed )
			return
		}
		set.each = append( set.each , compiled )
		set.fast.add( tokens , source , compiled )
	}
	if len( set.fast.nameSources ) > 0 {
		// The last name of a path is what these read: the part of each source after its **/.
		parts := []string{}
		for _ , source := range set.fast.nameSources {
			parts = append( parts , "(?:" + globNameSource( source ) + ")" )
		}
		if whole , failed := regexp.Compile( "(?s)" + strings.Join( parts , "|" ) ); failed == nil {
			set.fast.names = whole
		} else {
			err = fmt.Errorf( "the patterns could not be compiled: %w" , failed )
			set = nil
		}
	}
	return
}

// globNameSource is a regexp source for the last name of a path only: the
// source without its ^(?:/?|.*/) at the start.
func globNameSource( source string ) ( text string ) {
	text = "^" + strings.TrimPrefix( source , "^(?:/?|.*/)" )
	return
}

// bytesAsRunes has a rune for each byte, which is what the regexps read.
func bytesAsRunes( text string ) ( runes string ) {
	var out strings.Builder
	out.Grow( len( text ) * 2 )
	for at := 0; at < len( text ); at++ { out.WriteRune( rune( text[ at ] ) ) }
	runes = out.String()
	return
}

// asRunes has the path as the regexps read it, which is the same for plain ASCII.
func asRunes( path string ) ( runes string ) {
	runes = path
	for at := 0; at < len( path ); at++ {
		if path[ at ] >= 0x80 {
			runes = bytesAsRunes( path )
			return
		}
	}
	return
}

// IsMatch says whether any of the patterns fits the whole path.
func ( set *GlobSet ) IsMatch( path string ) ( matched bool ) {
	fast := &set.fast
	if fast.everything {
		matched = true
		return
	}
	if len( set.each ) == 0 { return }
	if fast.whole[ path ] {
		matched = true
		return
	}
	name := path[ strings.LastIndex( path , "/" ) + 1: ]
	for _ , text := range fast.tails[ name ] {
		if text == path || strings.HasSuffix( path , "/" + text ) {
			matched = true
			return
		}
	}
	if dot := strings.LastIndex( name , "." ); dot >= 0 && fast.extensions[ name[ dot: ] ] {
		matched = true
		return
	}
	for _ , prefix := range fast.prefixes {
		if strings.HasPrefix( path , prefix ) {
			matched = true
			return
		}
	}
	if fast.names != nil && fast.names.MatchString( asRunes( name ) ) {
		matched = true
		return
	}
	var runes string
	for _ , other := range fast.others {
		if other.need != "" && strings.Contains( path , other.need ) == false { continue }
		if runes == "" { runes = asRunes( path ) }
		if other.re.MatchString( runes ) {
			matched = true
			return
		}
	}
	return
}

// Matches is the places in the list of the patterns that fit the path, in order.
func ( set *GlobSet ) Matches( path string ) ( found []int ) {
	runes := asRunes( path )
	for at , one := range set.each {
		if one.MatchString( runes ) { found = append( found , at ) }
	}
	return
}

// Leave is what is not imported.
type Leave struct {
	// Excludes are the owner's own patterns, which count from the folder that is imported.
	Excludes *GlobSet
	// Junk is the usual junk. It goes by the whole path: what is in Android/data
	// is known as that when only this folder is imported.
	Junk *GlobSet
	// Top is the folder that is imported.
	Top string
}

// leaveBelow is a name in a folder.
func leaveBelow( folder string , name string ) ( path string ) {
	path = name
	if folder != "" { path = folder + "/" + name }
	return
}

// Has says whether the path is left out.
func ( leave *Leave ) Has( path string ) ( result bool ) {
	whole := leave.Top
	if path != "" { whole = leaveBelow( leave.Top , path ) }
	result = leave.Excludes.IsMatch( path ) || leave.Junk.IsMatch( strings.TrimLeft( whole , "/" ) )
	return
}
