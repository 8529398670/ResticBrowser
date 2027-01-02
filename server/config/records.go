package config

// Lists whose items are mappings of single values: restic.repos and
// restic.bays. Each item is kept as the text of a JSON object, so a list stays
// a list of texts for the Settings screen, the API and `config set`, and the
// code that owns the key reads and checks it (reposettings.Read, ReadBays).

import (
	fmt "fmt"
	sort "sort"
	strings "strings"

	yaml "gopkg.in/yaml.v3"
)

// RecordLists are the keys whose lists may hold mappings.
var RecordLists = []string{ "restic.repos" , "restic.bays" }

// RepoRecords is restic.repos in a File.
type RepoRecords []string

// BayRecords is restic.bays in a File.
type BayRecords []string

// UnmarshalYAML reads the items of restic.repos.
func ( records *RepoRecords ) UnmarshalYAML( node *yaml.Node ) ( err error ) {
	var items []string
	items , err = recordItems( "restic.repos" , node )
	*records = items
	return
}

// UnmarshalYAML reads the items of restic.bays.
func ( records *BayRecords ) UnmarshalYAML( node *yaml.Node ) ( err error ) {
	var items []string
	items , err = recordItems( "restic.bays" , node )
	*records = items
	return
}

// describeNode is what kind of thing a node is, for a message.
func describeNode( node *yaml.Node ) ( text string ) {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	switch {
	case node.Kind == yaml.ScalarNode && node.Tag == "!!null":
		text = "nothing"
	case node.Kind == yaml.ScalarNode:
		text = "a single value"
	case node.Kind == yaml.SequenceNode:
		text = "a list"
	default:
		text = "a mapping"
	}
	return
}

// recordItems turns a list of scalars and mappings into texts: a scalar stays
// as it is, a mapping becomes a JSON object of its single values. A key with
// no value is left out, as if the line were not there.
func recordItems( path string , node *yaml.Node ) ( items []string , err error ) {
	if node.Kind != yaml.SequenceNode {
		err = fmt.Errorf( "%s: expected a list, found %s (line %d)" , path , describeNode( node ) , node.Line )
		return
	}
	items = []string{}
	for _ , item := range node.Content {
		switch {
		case item.Kind == yaml.ScalarNode && item.Tag != "!!null":
			items = append( items , item.Value )
		case item.Kind == yaml.MappingNode:
			var text string
			if text , err = recordText( path , item ); err != nil { return }
			items = append( items , text )
		default:
			err = fmt.Errorf( "%s: a list holds only single values, found %s (line %d)" , path , describeNode( item ) , item.Line )
			return
		}
	}
	return
}

func recordText( path string , mapping *yaml.Node ) ( text string , err error ) {
	record := map[string]string{}
	seen := map[string]bool{}
	for at := 0; at + 1 < len( mapping.Content ); at += 2 {
		key , value := mapping.Content[ at ] , mapping.Content[ at + 1 ]
		if seen[ key.Value ] {
			err = fmt.Errorf( "line %d: duplicate key `%s`" , key.Line , key.Value )
			return
		}
		seen[ key.Value ] = true
		switch {
		case value.Kind == yaml.ScalarNode && value.Tag == "!!null":
			// Read as if the line were not there.
		case value.Kind == yaml.ScalarNode:
			record[ key.Value ] = value.Value
		default:
			err = fmt.Errorf( "%s: %s must be a single value, found %s (line %d)" , path , key.Value , describeNode( value ) , key.Line )
			return
		}
	}
	text = jsonObject( record )
	return
}

// jsonObject is a mapping of texts written the way serde_json writes one:
// keys in order, nothing escaped but what JSON requires.
func jsonObject( record map[string]string ) ( text string ) {
	keys := make( []string , 0 , len( record ) )
	for key := range record {
		keys = append( keys , key )
	}
	sort.Strings( keys )
	var out strings.Builder
	out.WriteByte( '{' )
	for at , key := range keys {
		if at > 0 { out.WriteByte( ',' ) }
		writeJSONText( &out , key )
		out.WriteByte( ':' )
		writeJSONText( &out , record[ key ] )
	}
	out.WriteByte( '}' )
	text = out.String()
	return
}

func writeJSONText( out *strings.Builder , text string ) {
	const hex = "0123456789abcdef"
	out.WriteByte( '"' )
	for _ , each := range []byte( text ) {
		switch {
		case each == '"':
			out.WriteString( `\"` )
		case each == '\\':
			out.WriteString( `\\` )
		case each == '\n':
			out.WriteString( `\n` )
		case each == '\r':
			out.WriteString( `\r` )
		case each == '\t':
			out.WriteString( `\t` )
		case each == 0x08:
			out.WriteString( `\b` )
		case each == 0x0c:
			out.WriteString( `\f` )
		case each < 0x20:
			out.WriteString( `\u00` )
			out.WriteByte( hex[ each >> 4 ] )
			out.WriteByte( hex[ each & 0xf ] )
		default:
			out.WriteByte( each )
		}
	}
	out.WriteByte( '"' )
}
