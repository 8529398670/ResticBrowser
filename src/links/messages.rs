//! What two linked servers say to each other. Either can be the newer one: a
//! new field needs a default.

use serde::{ Deserialize , Serialize };

/// Carries the token one server got from the other, or the one of a code.
pub const PEER_HEADER: &str = "x-restic-server";
/// Where a server says who it is, on its link port only.
pub const HELLO: &str = "/api/peer/hello";
/// Where a server links itself with the token of a code.
pub const LINK: &str = "/api/peer/link";
/// What `Hello::app` says.
pub const APP: &str = "restic-browser";
/// What a code begins with.
const CODE: &str = "rbl1.";

/// What anyone on the network gets to know.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Hello {
	pub app: String,
	pub id: String,
	pub name: String,
}

/// Who a server is, and how it is reached.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Reach {
	pub id: String,
	pub name: String,
	/// `192.168.1.5:32653`, the link port, nearest first.
	pub addresses: Vec<String>,
	/// Its public HTTPS address. Empty when it has none.
	pub url: String,
	/// The SHA-256 of the certificate on its link port. Empty when that is off.
	pub certificate: String,
}

/// Who a server is and a token for it. It is what a code holds, what is sent
/// with the token of that code, and the answer: each gives the other the token
/// to call it with.
#[derive( Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Join {
	pub reach: Reach,
	pub token: String,
}

impl Join {
	pub fn code( &self ) -> String {
		format!( "{CODE}{}" , crate::encryption::base64url( &serde_json::to_vec( self ).unwrap_or_default() ) )
	}

	pub fn from_code( code: &str ) -> Option<Join> {
		let text: String = code.chars().filter( |c| !c.is_whitespace() ).collect();
		let bytes = crate::encryption::from_base64url( text.strip_prefix( CODE )? )?;
		serde_json::from_slice( &bytes ).ok()
	}
}

/// A repo the other server may use.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Shared {
	pub repo: String,
	pub can_add: bool,
	/// Its drive or remote is there now.
	pub is_there: bool,
	pub total_bytes: Option<u64>,
	pub free_bytes: Option<u64>,
}

/// Both ways, every few minutes.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Greeting {
	pub reach: Reach,
	/// What the other one may use here. Not always said by the one that calls.
	pub shared: Option<Vec<Shared>>,
}

#[derive( Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Opened {
	pub password: String,
}
