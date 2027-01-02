package config

// What this app's own settings need besides their fields: the values the
// server reads as written, the rules the Rust server holds them to, and the
// entries of restic.bays.

import (
	json "encoding/json"
	fmt "fmt"
	io "io"
	strconv "strconv"
	strings "strings"

	reposettings "resticbrowser/server/reposettings"
)

func init() {
	// reposettings cannot import this package, which checks restic.repos with it.
	reposettings.InContainer = InContainer
}

// resticConfig is the restic section as the server reads it. The lists are
// never nil.
func resticConfig( section *ResticSection ) ( result ResticConfig ) {
	result = ResticConfig{
		Binary:           section.Binary,
		RcloneBinary:     section.RcloneBinary,
		RefreshMinutes:   section.RefreshMinutes,
		MaxProcesses:     section.MaxProcesses,
		PreviewMaxMB:     section.PreviewMaxMB,
		MapIntervalHours: section.MapIntervalHours,
		MapsKeep:         section.MapsKeep,
		Instances:        append( []string{} , section.Instances... ),
		Repos:            append( []string{} , section.Repos... ),
		Bays:             append( []string{} , section.Bays... ),
	}
	return
}

// ValidHostFolder says text can be docker.slots_dir, docker.rclone_dir or
// docker.restic_jobs_dir: empty (none), or a folder on the host that starts
// with / or ~/, with no : or line break, as these become docker run -v
// arguments.
func ValidHostFolder( text string ) ( ok bool ) {
	ok = text == "" ||
		( strings.HasPrefix( text , "/" ) || strings.HasPrefix( text , "~/" ) ) &&
			len( strings.TrimRight( text , "/" ) ) > 1 &&
			strings.ContainsAny( text , ":\n\r\t" ) == false
	return
}

// validUser is docker.user: empty, or user:group as two numbers above zero.
func validUser( user string ) ( ok bool ) {
	if user == "" {
		ok = true
		return
	}
	name , group , found := strings.Cut( user , ":" )
	ok = found && isID( name ) && isID( group )
	return
}

func isID( text string ) ( ok bool ) {
	id , err := strconv.ParseUint( text , 10 , 32 )
	ok = err == nil && id > 0 && strconv.FormatUint( id , 10 ) == text
	return
}

// BayEntry is one entry of restic.bays.
type BayEntry struct {
	Number uint32
	// Bridge is the serial number of the bay's USB bridge.
	Bridge string
}

// ReadBays reads every entry of restic.bays. When anything is wrong with them
// it answers all of it in problems, and bays is nil.
func ReadBays( entries []string ) ( bays []BayEntry , problems []string ) {
	found := []BayEntry{}
	numbers := map[uint32]bool{}
	bridges := map[string]bool{}
	for at , text := range entries {
		place := at + 1
		bay , ok := decodeBay( text )
		if ok == false {
			problems = append( problems , fmt.Sprintf( "entry %d needs number, a whole number, and bridge, a text in quotes, and nothing else" , place ) )
			continue
		}
		if bay.Number < 1 || bay.Number > 99 || numbers[ bay.Number ] {
			problems = append( problems , fmt.Sprintf( "entry %d: number must be 1 to 99 and used once" , place ) )
		} else {
			numbers[ bay.Number ] = true
		}
		if strings.TrimSpace( bay.Bridge ) == "" || bridges[ bay.Bridge ] {
			problems = append( problems , fmt.Sprintf( "entry %d: bridge must not be empty and is used once" , place ) )
		} else {
			bridges[ bay.Bridge ] = true
		}
		found = append( found , bay )
	}
	if len( problems ) == 0 {
		bays = found
	}
	return
}

// decodeBay reads the text of one entry: a number and a bridge, both texts,
// and no other key.
func decodeBay( text string ) ( bay BayEntry , ok bool ) {
	values , ok := decodeTexts( text , []string{ "number" , "bridge" } )
	if ok == false { return }
	number , there := values[ "number" ]
	bridge , also := values[ "bridge" ]
	if there == false || also == false {
		ok = false
		return
	}
	number = strings.TrimPrefix( strings.TrimSpace( number ) , "+" )
	parsed , err := strconv.ParseUint( number , 10 , 32 )
	if err != nil {
		ok = false
		return
	}
	bay = BayEntry{ Number: uint32( parsed ) , Bridge: bridge }
	return
}

// decodeTexts reads a JSON object whose values are all texts and whose keys
// are among allowed, each at most once.
func decodeTexts( text string , allowed []string ) ( values map[string]string , ok bool ) {
	decoder := json.NewDecoder( strings.NewReader( text ) )
	if first , err := decoder.Token(); err != nil || first != json.Delim( '{' ) { return }
	values = map[string]string{}
	for decoder.More() {
		token , err := decoder.Token()
		if err != nil { return }
		key , is_key := token.( string )
		if is_key == false { return }
		known := false
		for _ , name := range allowed {
			known = known || name == key
		}
		if _ , repeated := values[ key ]; known == false || repeated { return }
		var value any
		if err = decoder.Decode( &value ); err != nil { return }
		word , is_text := value.( string )
		if is_text == false { return }
		values[ key ] = word
	}
	if _ , err := decoder.Token(); err != nil { return }
	if _ , err := decoder.Token(); err != io.EOF { return }
	ok = true
	return
}
