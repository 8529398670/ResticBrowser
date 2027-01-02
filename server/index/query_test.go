package index

import (
	slices "slices"
	testing "testing"
)

func TestAFolderInsideAnotherBackedUpOneIsNotATop( t *testing.T ) {
	tops := func( paths ...string ) ( found []string ) {
		found = outermost( paths )
		return
	}
	if got := tops( "/a/b" , "/a/bc" , "/a/b/c/" , "/d/" , "relative" ); slices.Equal( got , []string{ "/a/b" , "/a/bc" , "/d" } ) == false { t.Errorf( "got %q" , got ) }
	if got := tops( "/a/b" , "/" , "/d" ); slices.Equal( got , []string{ "/" } ) == false { t.Errorf( "got %q" , got ) }
}

func TestTextIsLoweredTheWayRustDoesIt( t *testing.T ) {
	for text , want := range map[ string ]string{
		"INTRO": "intro" ,
		"日本語": "日本語" ,
		"ΟΔΥΣΣΕΥΣ": "οδυσσευς" ,
		"ΑΣ Β": "ας β" ,
		"Σ": "σ" ,
		"ΑΣ.": "ας." ,
		"İ": "i\u0307" ,
		"Straße": "straße" ,
	} {
		if got := lowercase( text ); got != want { t.Errorf( "%q: got %q, want %q" , text , got , want ) }
	}
}

func TestTextIsWrittenTheWayRustDebugsIt( t *testing.T ) {
	for text , want := range map[ string ]string{
		"a/b" : `"a/b"` ,
		"it's \"q\"\\" : `"it's \"q\"\\"` ,
		"a\nb\tc\rd\x00" : `"a\nb\tc\rd\0"` ,
		"é" : `"é"` ,
		"e\u0301" : `"e\u{301}"` ,
		"\x01" : `"\u{1}"` ,
		"\u00a0" : `"\u{a0}"` ,
		"\U0010ff41" : `"\u{10ff41}"` ,
		"日本語 🌸" : `"日本語 🌸"` ,
	} {
		if got := debugText( text ); got != want { t.Errorf( "%q: got %s, want %s" , text , got , want ) }
	}
	none := debugOptionText( nil )
	target := "x"
	if none != "None" || debugOptionText( &target ) != `Some("x")` { t.Error( "options are written wrong" ) }
}

func TestDatesDivideDownward( t *testing.T ) {
	for ms , want := range map[ int64 ]int64{ 0: 0 , 999: 0 , 1000: 1 , -1: -1 , -1000: -1 , -1001: -2 } {
		if got := floorDiv( ms , 1000 ); got != want { t.Errorf( "%d: got %d" , ms , got ) }
	}
}

func TestTimesOutOfRangeAreTheEpoch( t *testing.T ) {
	if TimeOf( 0 ).Unix() != 0 || TimeOf( 1 << 62 ).Unix() != 0 || TimeOf( 1500 ).UnixMilli() != 1500 || TimeOf( 1500 ).Location().String() != "UTC" { t.Error( "TimeOf is wrong" ) }
}

func TestTheLastOfEqualStatesIsTheNewest( t *testing.T ) {
	modified := int64( 5 )
	states := []state{
		{ path: "a" , last: 10 , version: Version{ Modified: &modified } } ,
		{ path: "b" , last: 10 , version: Version{ Modified: &modified } } ,
		{ path: "c" , last: 9 } ,
	}
	if found := newest( states ); found.path != "b" { t.Errorf( "got %s" , found.path ) }
	if newest( nil ) != nil { t.Error( "nothing has no newest" ) }
	// None is smaller than any date.
	states = []state{ { path: "a" , last: 10 , version: Version{ Modified: &modified } } , { path: "b" , last: 10 } }
	if found := newest( states ); found.path != "a" { t.Errorf( "got %s" , found.path ) }
}

func TestContentsAreNumberedBySameThenLikely( t *testing.T ) {
	content := func( text string ) *string { return &text }
	seconds := func( ms int64 ) *int64 { return &ms }
	big := NeverCut
	states := []state{
		{ eye: 0 , version: Version{ Kind: KindFile , Size: big , Content: content( "a" ) , Modified: seconds( 5000 ) } } ,
		{ eye: 1 , version: Version{ Kind: KindFile , Size: big , Content: content( "b" ) , Modified: seconds( 5999 ) } } ,
		{ eye: 1 , version: Version{ Kind: KindFile , Size: big , Content: content( "a" ) , Modified: seconds( 1 ) } } ,
		{ eye: 0 , version: Version{ Kind: KindFile , Size: big , Content: content( "c" ) , Modified: seconds( 5000 ) } } ,
		{ eye: 1 , version: Version{ Kind: KindFile , Size: 10 , Content: content( "d" ) , Modified: seconds( 5000 ) } } ,
	}
	got := numberContents( states )
	want := []numbered{ { 0 , false } , { 0 , true } , { 0 , false } , { 1 , false } , { 2 , false } }
	if slices.Equal( got , want ) == false { t.Errorf( "got %v, want %v" , got , want ) }
	// In one repo, a different content is never only likely the same.
	states[ 1 ].eye = 0
	if got = numberContents( states ); got[ 1 ].likely { t.Error( "one repo's contents were only likely the same" ) }
}
