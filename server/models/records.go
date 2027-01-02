package models

import (
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	sort "sort"
	strings "strings"
	time "time"
	unicode "unicode"

	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
	refusal "resticbrowser/server/refusal"
)

// What the records of this app share: reading and changing one inside a
// transaction, the words of an enum in JSON, the keys of names, and the
// tokens of linked computers and servers. They stand in for what Rust's Tx
// offers (get, list, find, update) and for its serde derives.

// getRecord is the record at key, or nil when there is none.
func getRecord[ T any ]( tx *db.Tx , bucket string , key []byte ) ( record *T , err error ) {
	found := new( T )
	err = tx.Get( bucket , key , found )
	if errors.Is( err , db.ErrNotFound ) {
		err = nil
		return
	}
	if err != nil { return }
	record = found
	return
}

// listRecords is every record of a bucket, in key order.
func listRecords[ T any ]( tx *db.Tx , bucket string ) ( records []*T , err error ) {
	records = []*T{}
	err = tx.ForEach( bucket,
		func() any { return new( T ) },
		func( key []byte , item any ) bool {
			records = append( records , item.( *T ) )
			return true
		})
	return
}

// findRecord is the first record, in key order, that wanted accepts, or nil.
func findRecord[ T any ]( tx *db.Tx , bucket string , wanted func( record *T ) bool ) ( found *T , err error ) {
	records , err := listRecords[ T ]( tx , bucket )
	if err != nil { return }
	for _ , record := range records {
		if wanted( record ) {
			found = record
			return
		}
	}
	return
}

// updateRecord changes one record in place and answers how it is now, or nil
// when it is not there. A failing change leaves it as it was.
func updateRecord[ T any ]( tx *db.Tx , bucket string , key []byte , change func( record *T ) error ) ( record *T , err error ) {
	record , err = getRecord[ T ]( tx , bucket , key )
	if err != nil || record == nil { return }
	if err = change( record ); err != nil {
		record = nil
		return
	}
	err = tx.Put( bucket , key , record )
	return
}

// deleteRecordsWhere deletes every record that doomed accepts.
func deleteRecordsWhere[ T any ]( tx *db.Tx , bucket string , doomed func( record *T ) bool ) ( err error ) {
	_ , err = tx.DeleteWhere( bucket,
		func() any { return new( T ) },
		func( key []byte , item any ) bool { return doomed( item.( *T ) ) })
	return
}

// nonNil is a list that writes as [] in JSON, never as null.
func nonNil[ T any ]( list []T ) ( result []T ) {
	result = list
	if result == nil { result = []T{} }
	return
}

func nowUTC() ( now time.Time ) {
	now = time.Now().UTC()
	return
}

func timePointer( at time.Time ) ( pointer *time.Time ) {
	pointer = &at
	return
}

// isPast is Rust's Time::is_past.
func isPast( at time.Time ) ( past bool ) {
	past = at.Before( time.Now() )
	return
}

// isPastOrNone is is_none_or( Time::is_past ).
func isPastOrNone( at *time.Time ) ( result bool ) {
	result = at == nil || isPast( *at )
	return
}

// compareTimes orders as Rust's Option<Time> does: none first.
func compareTimes( a *time.Time , b *time.Time ) ( order int ) {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	}
	return a.Compare( *b )
}

// laterTime is the later of two optional times: none only when both are.
func laterTime( a *time.Time , b *time.Time ) ( later *time.Time ) {
	later = a
	if compareTimes( a , b ) < 0 { later = b }
	return
}

// lowerKey is how a name becomes a key: Rust's str::to_lowercase, which is
// the full Unicode mapping, so it differs from strings.ToLower in the capital
// dotted I and in a capital sigma that ends a word.
func lowerKey( name string ) ( key string ) {
	runes := []rune( name )
	var out strings.Builder
	for at , char := range runes {
		switch {
		case char == 'Σ':
			if isCasedBefore( runes[ :at ] ) && isCasedAfter( runes[ at + 1: ] ) == false {
				out.WriteRune( 'ς' )
			} else {
				out.WriteRune( 'σ' )
			}
		case char == 0x130:
			out.WriteString( "i\u0307" )
		default:
			out.WriteRune( unicode.ToLower( char ) )
		}
	}
	key = out.String()
	return
}

func isCased( char rune ) ( cased bool ) {
	cased = unicode.IsUpper( char ) || unicode.IsLower( char ) || unicode.IsTitle( char ) || unicode.Is( unicode.Other_Lowercase , char ) || unicode.Is( unicode.Other_Uppercase , char )
	return
}

// isCaseIgnorable is the Unicode property of letters that do not count between
// two cased ones: marks, format characters, modifiers and a few marks of punctuation.
func isCaseIgnorable( char rune ) ( ignorable bool ) {
	switch char {
	case '\'' , '.' , ':' , '^' , '`' , 0xa8 , 0xad , 0xaf , 0xb4 , 0xb7 , 0xb8 , 0x387 , 0x55f , 0x5f4 , 0x2018 , 0x2019 , 0x2024 , 0x2027 , 0xfe13 , 0xfe52 , 0xfe55 , 0xff07 , 0xff0e , 0xff1a:
		return true
	}
	ignorable = unicode.In( char , unicode.Mn , unicode.Me , unicode.Cf , unicode.Lm , unicode.Sk )
	return
}

// isCasedBefore says the nearest letter before, past the ignorable ones, is cased.
func isCasedBefore( before []rune ) ( cased bool ) {
	for at := len( before ) - 1; at >= 0; at-- {
		if isCaseIgnorable( before[ at ] ) { continue }
		cased = isCased( before[ at ] )
		return
	}
	return
}

func isCasedAfter( after []rune ) ( cased bool ) {
	for _ , char := range after {
		if isCaseIgnorable( char ) { continue }
		cased = isCased( char )
		return
	}
	return
}

// sealField seals text for a record's field with the subkey of purpose (what
// Rust's tx.key( PURPOSE ).seal_text does).
func sealField( tx *db.Tx , purpose string , plain string ) ( sealed string , err error ) {
	sealed , err = encryption.ChaChaEncryptString( encryption.SubKey( tx.Store().Root() , purpose ) , plain )
	return
}

func openField( tx *db.Tx , purpose string , sealed string ) ( plain string , err error ) {
	plain , err = encryption.ChaChaDecryptBase64String( encryption.SubKey( tx.Store().Root() , purpose ) , sealed )
	return
}

// readEnum reads the word of a unit enum variant, as serde does: an unknown
// word is an error that lists the words.
func readEnum( raw []byte , words []string ) ( index int , err error ) {
	var text string
	if err = json.Unmarshal( raw , &text ); err != nil { return }
	for at , word := range words {
		if word == text {
			index = at
			return
		}
	}
	quoted := make( []string , 0 , len( words ) )
	for _ , word := range words { quoted = append( quoted , "`" + word + "`" ) }
	expected := "one of " + strings.Join( quoted , ", " )
	if len( quoted ) == 2 { expected = quoted[ 0 ] + " or " + quoted[ 1 ] }
	err = fmt.Errorf( "unknown variant `%s`, expected %s" , text , expected )
	return
}

// maxCredentialChars is the longest token text read at all: anything longer is not one.
const maxCredentialChars = 256

// parseToken reads "<id>.<secret>" after trimming white space and slashes.
// The callers answer the same whatever was wrong.
func parseToken( text string ) ( id string , secret string , ok bool ) {
	text = strings.TrimFunc( text , func( char rune ) bool { return unicode.IsSpace( char ) || char == '/' } )
	if len( text ) > maxCredentialChars { return }
	id , secret , found := strings.Cut( text , "." )
	if found == false { return }
	urlSafe := func( part string ) bool {
		if part == "" { return false }
		for at := 0; at < len( part ); at++ {
			char := part[ at ]
			if ( char >= 'a' && char <= 'z' ) == false && ( char >= 'A' && char <= 'Z' ) == false && ( char >= '0' && char <= '9' ) == false && char != '-' && char != '_' { return false }
		}
		return true
	}
	ok = urlSafe( id ) && urlSafe( secret )
	if ok == false { id , secret = "" , "" }
	return
}

func joinToken( id string , secret string ) ( token string ) {
	token = id + "." + secret
	return
}

// randomToken is a random token of n bytes in base64url.
func randomToken( bytes int ) ( token string ) {
	token = encryption.GenerateURLToken( bytes )
	return
}

// hashToken is the stored form of a random secret: the hash of its text.
func hashToken( secret string ) ( hash string ) {
	hash = encryption.Sha256Hex( secret )
	return
}

func tokenMatches( secret string , stored_hash string ) ( same bool ) {
	same = encryption.ConstantTimeEqual( hashToken( secret ) , stored_hash )
	return
}

// notAuthenticated is a 401 the caller branches on.
func notAuthenticated( message string ) ( err error ) {
	err = &refusal.Refusal{ Status: 401 , Code: "not_authenticated" , Message: message }
	return
}

// conflictField is a 409 about one request field.
func conflictField( field string , message string ) ( err error ) {
	err = &refusal.Refusal{ Status: 409 , Code: "conflict" , Message: message , Field: field }
	return
}

// sortNewestFirst orders by time, then id, the later first (Rust compares the
// pair ( time , id ) and reverses it).
func sortNewestFirst[ T any ]( all []*T , key func( one *T ) ( *time.Time , string ) ) {
	sort.SliceStable( all , func( i int , j int ) bool {
		left_time , left_id := key( all[ i ] )
		right_time , right_id := key( all[ j ] )
		if order := compareTimes( right_time , left_time ); order != 0 { return order < 0 }
		return right_id < left_id
	})
}

// sortOldestFirst orders by time, then id, the earlier first.
func sortOldestFirst[ T any ]( all []*T , key func( one *T ) ( *time.Time , string ) ) {
	sort.SliceStable( all , func( i int , j int ) bool {
		left_time , left_id := key( all[ i ] )
		right_time , right_id := key( all[ j ] )
		if order := compareTimes( left_time , right_time ); order != 0 { return order < 0 }
		return left_id < right_id
	})
}
