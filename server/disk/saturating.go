package disk

import (
	bits "math/bits"
)

// mulSaturating is a times b, or the largest uint64 where that overflows, as
// Rust's saturating_mul.
func mulSaturating( a uint64 , b uint64 ) ( product uint64 ) {
	high , low := bits.Mul64( a , b )
	product = low
	if high != 0 { product = ^uint64( 0 ) }
	return
}
