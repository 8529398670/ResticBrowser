package index

import (
	json "encoding/json"
	fmt "fmt"
	iter "iter"
	slices "slices"
)

// Runs is a set of snapshot numbers, kept as ranges: a file that never changes
// is in hundreds of snapshots in a row, and is one range. It is stored as a
// list of [ first , last ] pairs.
type Runs struct {
	pairs [][ 2 ]uint32
}

// RunsOne is the set of one number.
func RunsOne( number uint32 ) ( runs Runs ) {
	runs.pairs = [][ 2 ]uint32{ { number , number } }
	return
}

// IsEmpty says whether no number is in it.
func ( runs Runs ) IsEmpty() ( result bool ) {
	result = len( runs.pairs ) == 0
	return
}

// Clone is a copy that shares nothing.
func ( runs Runs ) Clone() ( result Runs ) {
	result.pairs = slices.Clone( runs.pairs )
	return
}

// All goes through every number, smallest first.
func ( runs Runs ) All() ( numbers iter.Seq[ uint32 ] ) {
	numbers = func( yield func( uint32 ) bool ) {
		for _ , pair := range runs.pairs {
			// 64 bits, so a range that ends at the largest number ends.
			for number := uint64( pair[ 0 ] ); number <= uint64( pair[ 1 ] ); number++ {
				if yield( uint32( number ) ) == false { return }
			}
		}
	}
	return
}

// Has says whether a number is in it.
func ( runs Runs ) Has( number uint32 ) ( result bool ) {
	for _ , pair := range runs.pairs {
		if number < pair[ 0 ] { return }
		if number <= pair[ 1 ] {
			result = true
			return
		}
	}
	return
}

// Any says whether some number is one that wanted accepts.
func ( runs Runs ) Any( wanted func( uint32 ) bool ) ( result bool ) {
	for number := range runs.All() {
		if wanted( number ) {
			result = true
			return
		}
	}
	return
}

// Add puts the numbers of other in, and joins ranges that touch.
func ( runs *Runs ) Add( other Runs ) {
	all := make( [][ 2 ]uint32 , 0 , len( runs.pairs ) + len( other.pairs ) )
	all = append( all , runs.pairs... )
	all = append( all , other.pairs... )
	slices.SortFunc( all , func( a [ 2 ]uint32 , b [ 2 ]uint32 ) ( order int ) {
		switch {
		case a[ 0 ] != b[ 0 ]:
			order = compareNumbers( a[ 0 ] , b[ 0 ] )
		default:
			order = compareNumbers( a[ 1 ] , b[ 1 ] )
		}
		return
	})
	joined := make( [][ 2 ]uint32 , 0 , len( all ) )
	for _ , pair := range all {
		if len( joined ) > 0 {
			before := &joined[ len( joined ) - 1 ]
			// Saturating: a range that ends at the largest number takes what follows.
			if uint64( pair[ 0 ] ) <= uint64( before[ 1 ] ) + 1 {
				before[ 1 ] = max( before[ 1 ] , pair[ 1 ] )
				continue
			}
		}
		joined = append( joined , pair )
	}
	runs.pairs = joined
}

// Keep leaves only the numbers wanted accepts.
func ( runs *Runs ) Keep( wanted func( uint32 ) bool ) {
	kept := make( [][ 2 ]uint32 , 0 , len( runs.pairs ) )
	for number := range runs.All() {
		if wanted( number ) == false { continue }
		if len( kept ) > 0 {
			before := &kept[ len( kept ) - 1 ]
			if uint64( before[ 1 ] ) + 1 == uint64( number ) {
				before[ 1 ] = number
				continue
			}
		}
		kept = append( kept , [ 2 ]uint32{ number , number } )
	}
	runs.pairs = kept
}

// Equal says whether both hold the same numbers.
func ( runs Runs ) Equal( other Runs ) ( result bool ) {
	result = slices.Equal( runs.pairs , other.pairs )
	return
}

func compareNumbers( a uint32 , b uint32 ) ( order int ) {
	switch {
	case a < b:
		order = -1
	case a > b:
		order = 1
	}
	return
}

// MarshalJSON writes the pairs, and [] for none.
func ( runs Runs ) MarshalJSON() ( raw []byte , err error ) {
	pairs := runs.pairs
	if pairs == nil {
		pairs = [][ 2 ]uint32{}
	}
	raw , err = json.Marshal( pairs )
	return
}

// UnmarshalJSON reads what MarshalJSON writes.
func ( runs *Runs ) UnmarshalJSON( raw []byte ) ( err error ) {
	var pairs [][ 2 ]uint32
	if err = json.Unmarshal( raw , &pairs ) ; err != nil {
		err = fmt.Errorf( "runs: %w" , err )
		return
	}
	runs.pairs = pairs
	return
}
