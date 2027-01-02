//! Writes every record of a redb database of the Rust version to standard
//! output, for `tools/redb-import` to make the Go version's database of. Values
//! stay sealed as they are: no key is needed, and nothing secret is opened. The
//! database is opened read-only, and must be a copy or not be in use.
//!
//! One line a record: the table, the key and the value, the last two in hex.
//! A sequence is `#sequences`, its name in hex and its last number. The last
//! line is `#end` and the number of lines before it.

use std::io::{ BufWriter , Write };
use std::process::ExitCode;

use redb::{ ReadOnlyDatabase , ReadableDatabase , ReadableTable , TableDefinition , TableHandle };

type Problem = Box<dyn std::error::Error>;

fn hex( bytes: &[ u8 ] ) -> String {
	bytes.iter().map( |byte| format!( "{byte:02x}" ) ).collect()
}

fn export( path: &str ) -> Result<() , Problem> {
	let db = ReadOnlyDatabase::open( path )?;
	let tx = db.begin_read()?;
	let mut names: Vec<String> = tx.list_tables()?.map( |table| table.name().to_string() ).collect();
	names.sort();
	let mut out = BufWriter::new( std::io::stdout().lock() );
	let mut lines = 0u64;
	for name in &names {
		if name == "sequences" {
			let table = tx.open_table( TableDefinition::<&str , u64>::new( name ) )?;
			for row in table.iter()? {
				let ( key , last ) = row?;
				writeln!( out , "#sequences {} {}" , hex( key.value().as_bytes() ) , last.value() )?;
				lines += 1;
			}
			continue;
		}
		let table = tx.open_table( TableDefinition::<&[ u8 ] , &[ u8 ]>::new( name ) )?;
		for row in table.iter()? {
			let ( key , value ) = row?;
			writeln!( out , "{name} {} {}" , hex( key.value() ) , hex( value.value() ) )?;
			lines += 1;
		}
	}
	writeln!( out , "#end {lines}" )?;
	out.flush()?;
	Ok( () )
}

fn main() -> ExitCode {
	let Some( path ) = std::env::args().nth( 1 ) else {
		eprintln!( "Usage: redb-export <database> > <export>" );
		return ExitCode::from( 2 );
	};
	match export( &path ) {
		Ok( () ) => ExitCode::SUCCESS,
		Err( err ) => {
			eprintln!( "{path}: {err}" );
			ExitCode::FAILURE
		}
	}
}
