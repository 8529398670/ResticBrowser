//! File names as text. A Unix name can be any bytes; the ones that are not
//! UTF-8 are kept as characters from the end of a private-use plane, so a path
//! can be shown, sent and asked for again without losing which file it is.

use std::ffi::{ OsStr , OsString };

const FIRST: u32 = 0x10_FF00;

pub fn to_text( name: &OsStr ) -> String {
	let mut text = String::new();
	for chunk in name.as_encoded_bytes().utf8_chunks() {
		text.push_str( chunk.valid() );
		text.extend( chunk.invalid().iter().filter_map( |byte| char::from_u32( FIRST + u32::from( *byte ) ) ) );
	}
	text
}

#[cfg( unix )]
pub fn to_os( text: &str ) -> OsString {
	use std::os::unix::ffi::OsStringExt;

	let mut bytes = Vec::with_capacity( text.len() );
	for each in text.chars() {
		match u32::from( each ).checked_sub( FIRST ).and_then( |byte| u8::try_from( byte ).ok() ) {
			Some( byte ) => bytes.push( byte ),
			None => bytes.extend_from_slice( each.encode_utf8( &mut [ 0; 4 ] ).as_bytes() ),
		}
	}
	OsString::from_vec( bytes )
}

#[cfg( not( unix ) )]
pub fn to_os( text: &str ) -> OsString {
	text.into()
}

#[cfg( all( test , unix ) )]
mod tests {
	use super::*;
	use std::os::unix::ffi::OsStrExt;

	#[test]
	fn a_name_of_any_bytes_comes_back() {
		for name in [ &b"plain"[ .. ] , "r\u{e9}sum\u{e9} \u{1f338}".as_bytes() , b"bad\xff\xfe\x80name" ] {
			let name = OsStr::from_bytes( name );
			assert_eq!( to_os( &to_text( name ) ) , name );
		}
	}
}
