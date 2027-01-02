package restic

// Restic jobs that run on the host beside this app (companion/jobs), to show
// how they are doing. Their files are only read.

import (
	bytes "bytes"
	json "encoding/json"
	fmt "fmt"
	math "math"
	os "os"
	user "os/user"
	filepath "path/filepath"
	sort "sort"
	strconv "strconv"
	strings "strings"
	utf8 "unicode/utf8"

	config "resticbrowser/server/config"
)

const (
	// outsideContainerJobs is where docker/run.sh mounts the two folders of docker.restic_jobs_dir.
	outsideContainerJobs = "/run/restic-jobs"
	// outsideLimit: the files are small. A larger one is not ours.
	outsideLimit = 4 << 20
	// outsideSilent is how long a running job may go without writing its state: it does every 2 seconds.
	outsideSilent = 30.0
)

// Job is one restic job of the host.
type Job struct {
	Name  string
	Title string
	// Status is running, waiting, stopped, failed or done.
	Status  string
	Message *string
	// Updated is seconds since 1970, as all times here.
	Updated float64
	Steps   []JobStep
}

// JobStep is one step of a job.
type JobStep struct {
	ID    string
	Title string
	// Status is pending, running, failed or done.
	Status  string
	Percent *float64
	Started *float64
	Ended   *float64
	// Finish is when it is likely to be done.
	Finish  *float64
	Part    *[2]uint64
	Count   *JobCount
	Bytes   *[2]uint64
	Errors  *uint64
	Warning *string
	Summary *JobSummary
}

// JobCount is how many of what a step has gone through.
type JobCount struct {
	Done  uint64
	Total uint64
	Of    string
}

// JobSummary is what a backup step says at its end.
type JobSummary struct {
	FilesUnmodified     uint64
	TotalFilesProcessed uint64
	TotalBytesProcessed uint64
	DataAdded           uint64
	DataAddedPacked     *uint64
}

// IsLive says its program still tells how it goes.
func ( job *Job ) IsLive( now float64 ) ( live bool ) {
	live = job.Status != "running" && job.Status != "waiting" || now - job.Updated < outsideSilent
	return
}

// rank is running, then stopped and failed, then waiting, then done.
func ( job *Job ) rank() ( rank int ) {
	switch job.Status {
	case "running":
		rank = 0
	case "waiting":
		rank = 2
	case "done":
		rank = 3
	default:
		rank = 1
	}
	return
}

// OutsideJobsRoot is docker.restic_jobs_dir as this process sees it.
func OutsideJobsRoot( cfg *config.Config ) ( root string , ok bool ) {
	named := cfg.Docker.ResticJobsDir
	if named == "" { return }
	rest , is_home := strings.CutPrefix( named , "~/" )
	switch {
	case config.InContainer():
		root , ok = outsideContainerJobs , true
	case is_home:
		home := os.Getenv( "HOME" )
		if home == "" {
			if found , err := user.Current(); err == nil { home = found.HomeDir }
		}
		if home != "" { root , ok = filepath.Join( home , rest ) , true }
	default:
		root , ok = named , true
	}
	return
}

// The files are read as serde_json reads a struct with #[serde( default )]: a
// field that is missing is the default, one of the wrong kind throws the whole
// file out, and a name that comes twice does as well.

func outsideObject( raw []byte ) ( fields map[string]json.RawMessage , err error ) {
	decoder := json.NewDecoder( bytes.NewReader( raw ) )
	token , err := decoder.Token()
	if err != nil { return }
	if token != json.Delim( '{' ) {
		err = fmt.Errorf( "not an object" )
		return
	}
	fields = map[string]json.RawMessage{}
	for decoder.More() {
		key , err := decoder.Token()
		if err != nil { return nil , err }
		name , _ := key.( string )
		var value json.RawMessage
		if err = decoder.Decode( &value ); err != nil { return nil , err }
		if _ , twice := fields[ name ]; twice { return nil , fmt.Errorf( "duplicate field %s" , name ) }
		fields[ name ] = value
	}
	return
}

func outsideIsNull( raw json.RawMessage ) ( null bool ) {
	null = string( bytes.TrimSpace( raw ) ) == "null"
	return
}

func outsideString( raw json.RawMessage , out *string ) ( err error ) {
	if raw == nil { return }
	err = json.Unmarshal( raw , out )
	if err == nil && outsideIsNull( raw ) { err = fmt.Errorf( "not a string" ) }
	return
}

func outsideOptionalString( raw json.RawMessage , out **string ) ( err error ) {
	if raw == nil || outsideIsNull( raw ) { return }
	var text string
	if err = json.Unmarshal( raw , &text ); err == nil { *out = &text }
	return
}

// outsideU64 reads a whole number that is not negative: 1.0 and 1e3 are not.
func outsideU64( raw json.RawMessage ) ( number uint64 , err error ) {
	text := string( bytes.TrimSpace( raw ) )
	for _ , char := range text {
		if char < '0' || char > '9' {
			err = fmt.Errorf( "not a whole number" )
			return
		}
	}
	number , err = strconv.ParseUint( text , 10 , 64 )
	return
}

func outsideF64( raw json.RawMessage ) ( number float64 , err error ) {
	text := string( bytes.TrimSpace( raw ) )
	if text == "" || ( text[ 0 ] != '-' && ( text[ 0 ] < '0' || text[ 0 ] > '9' ) ) {
		err = fmt.Errorf( "not a number" )
		return
	}
	number , err = strconv.ParseFloat( text , 64 )
	if err == nil && ( math.IsInf( number , 0 ) || math.IsNaN( number ) ) { err = fmt.Errorf( "out of range" ) }
	return
}

func outsideOptionalF64( raw json.RawMessage , out **float64 ) ( err error ) {
	if raw == nil || outsideIsNull( raw ) { return }
	number , err := outsideF64( raw )
	if err == nil { *out = &number }
	return
}

func outsideOptionalU64( raw json.RawMessage , out **uint64 ) ( err error ) {
	if raw == nil || outsideIsNull( raw ) { return }
	number , err := outsideU64( raw )
	if err == nil { *out = &number }
	return
}

// outsideArray splits a JSON array into its members.
func outsideArray( raw json.RawMessage ) ( members []json.RawMessage , err error ) {
	if bytes.HasPrefix( bytes.TrimSpace( raw ) , []byte( "[" ) ) == false {
		err = fmt.Errorf( "not a list" )
		return
	}
	err = json.Unmarshal( raw , &members )
	return
}

func outsidePair( raw json.RawMessage , out **[2]uint64 ) ( err error ) {
	if raw == nil || outsideIsNull( raw ) { return }
	members , err := outsideArray( raw )
	if err != nil { return }
	if len( members ) != 2 {
		err = fmt.Errorf( "not a pair" )
		return
	}
	var pair [2]uint64
	for at , member := range members {
		if pair[ at ] , err = outsideU64( member ); err != nil { return }
	}
	*out = &pair
	return
}

func outsideCount( raw json.RawMessage , out **JobCount ) ( err error ) {
	if raw == nil || outsideIsNull( raw ) { return }
	members , err := outsideArray( raw )
	if err != nil { return }
	if len( members ) != 3 {
		err = fmt.Errorf( "not a triple" )
		return
	}
	count := JobCount{}
	if count.Done , err = outsideU64( members[ 0 ] ); err != nil { return }
	if count.Total , err = outsideU64( members[ 1 ] ); err != nil { return }
	if err = outsideString( members[ 2 ] , &count.Of ); err != nil { return }
	*out = &count
	return
}

func outsideSummary( raw json.RawMessage , out **JobSummary ) ( err error ) {
	if raw == nil || outsideIsNull( raw ) { return }
	fields , err := outsideObject( raw )
	if err != nil { return }
	summary := JobSummary{}
	for name , target := range map[string]*uint64{ "files_unmodified": &summary.FilesUnmodified , "total_files_processed": &summary.TotalFilesProcessed , "total_bytes_processed": &summary.TotalBytesProcessed , "data_added": &summary.DataAdded } {
		if value , has := fields[ name ]; has {
			if *target , err = outsideU64( value ); err != nil { return }
		}
	}
	if err = outsideOptionalU64( fields[ "data_added_packed" ] , &summary.DataAddedPacked ); err != nil { return }
	*out = &summary
	return
}

func outsideStep( raw json.RawMessage ) ( step JobStep , err error ) {
	fields , err := outsideObject( raw )
	if err != nil { return }
	for name , target := range map[string]*string{ "id": &step.ID , "title": &step.Title , "status": &step.Status } {
		if err = outsideString( fields[ name ] , target ); err != nil { return }
	}
	for name , target := range map[string]**float64{ "percent": &step.Percent , "started": &step.Started , "ended": &step.Ended , "finish": &step.Finish } {
		if err = outsideOptionalF64( fields[ name ] , target ); err != nil { return }
	}
	if err = outsidePair( fields[ "part" ] , &step.Part ); err != nil { return }
	if err = outsideCount( fields[ "count" ] , &step.Count ); err != nil { return }
	if err = outsidePair( fields[ "bytes" ] , &step.Bytes ); err != nil { return }
	if err = outsideOptionalU64( fields[ "errors" ] , &step.Errors ); err != nil { return }
	if err = outsideOptionalString( fields[ "warning" ] , &step.Warning ); err != nil { return }
	err = outsideSummary( fields[ "summary" ] , &step.Summary )
	return
}

func outsideJob( raw []byte ) ( job Job , err error ) {
	fields , err := outsideObject( raw )
	if err != nil { return }
	for name , target := range map[string]*string{ "name": &job.Name , "title": &job.Title , "status": &job.Status } {
		if err = outsideString( fields[ name ] , target ); err != nil { return }
	}
	if err = outsideOptionalString( fields[ "message" ] , &job.Message ); err != nil { return }
	if value , has := fields[ "updated" ]; has {
		if job.Updated , err = outsideF64( value ); err != nil { return }
	}
	job.Steps = []JobStep{}
	if value , has := fields[ "steps" ]; has {
		var members []json.RawMessage
		if members , err = outsideArray( value ); err != nil { return }
		for _ , member := range members {
			step , failed := outsideStep( member )
			if failed != nil {
				err = failed
				return
			}
			job.Steps = append( job.Steps , step )
		}
	}
	return
}

// outsideNeeds reads only what the order needs of a definition, the jobs
// that each step waits for. What a job runs is never read out of here.
func outsideNeeds( raw []byte ) ( needs []string , err error ) {
	needs = []string{}
	fields , err := outsideObject( raw )
	if err != nil { return }
	value , has := fields[ "steps" ]
	if has == false { return }
	steps , err := outsideArray( value )
	if err != nil { return }
	for _ , step := range steps {
		defined , failed := outsideObject( step )
		if failed != nil { return nil , failed }
		listed , has := defined[ "needs" ]
		if has == false { continue }
		all , failed := outsideArray( listed )
		if failed != nil { return nil , failed }
		for _ , one := range all {
			need , failed := outsideObject( one )
			if failed != nil { return nil , failed }
			var job *string
			if failed = outsideOptionalString( need[ "job" ] , &job ); failed != nil { return nil , failed }
			if job != nil { needs = append( needs , *job ) }
		}
	}
	return
}

// outsideReadAll reads every small .json file of a folder that reads, by its
// name without the extension, in the order of the names.
func outsideReadAll( folder string ) ( all map[string][]byte , names []string ) {
	all = map[string][]byte{}
	entries , _ := os.ReadDir( folder )
	for _ , entry := range entries {
		name := entry.Name()
		dot := strings.LastIndex( name , "." )
		// Rust's extension: a name that is only a dot and an extension has none.
		if dot <= 0 || name[ dot: ] != ".json" || utf8.ValidString( name ) == false { continue }
		file := filepath.Join( folder , name )
		facts , err := os.Stat( file )
		if err != nil || facts.Mode().IsRegular() == false || facts.Size() > outsideLimit { continue }
		raw , err := os.ReadFile( file )
		if err != nil || utf8.Valid( raw ) == false || json.Valid( raw ) == false { continue }
		all[ name[ :dot ] ] = raw
		names = append( names , name[ :dot ] )
	}
	sort.Strings( names )
	return
}

// OutsideJobs is every job, in the order to show them.
func OutsideJobs( root string ) ( jobs []Job ) {
	needs := map[string][]string{}
	defs , names := outsideReadAll( filepath.Join( root , "defs" ) )
	for _ , name := range names {
		if found , err := outsideNeeds( defs[ name ] ); err == nil { needs[ name ] = found }
	}
	jobs = []Job{}
	states , names := outsideReadAll( filepath.Join( root , "state" ) )
	for _ , name := range names {
		job , err := outsideJob( states[ name ] )
		if err != nil { continue }
		if job.Message != nil {
			kept := outsideWithoutPasswords( *job.Message )
			job.Message = nil
			if kept != "" { job.Message = &kept }
		}
		job.Name = name
		jobs = append( jobs , job )
	}
	// Not by the last change alone: waiting jobs all change every 2 seconds.
	done := func( job *Job ) ( value float64 ) {
		if job.Status == "done" { value = -job.Updated }
		return
	}
	place := func( job *Job ) ( value int ) {
		if job.Status != "done" { value = outsideQueuePlace( needs , job.Name , nil ) }
		return
	}
	sort.SliceStable( jobs , func( a int , b int ) ( before bool ) {
		one , other := &jobs[ a ] , &jobs[ b ]
		if one.rank() != other.rank() { return one.rank() < other.rank() }
		if place( one ) != place( other ) { return place( one ) < place( other ) }
		if compared := outsideTotalCompare( done( one ) , done( other ) ); compared != 0 { return compared < 0 }
		return one.Name < other.Name
	})
	return
}

// outsideTotalCompare orders numbers as Rust's total_cmp does: -0 comes before 0.
func outsideTotalCompare( a float64 , b float64 ) ( order int ) {
	left , right := int64( math.Float64bits( a ) ) , int64( math.Float64bits( b ) )
	left ^= int64( uint64( left >> 63 ) >> 1 )
	right ^= int64( uint64( right >> 63 ) >> 1 )
	switch {
	case left < right:
		order = -1
	case left > right:
		order = 1
	}
	return
}

// outsideQueuePlace is how many jobs have to finish before this one.
func outsideQueuePlace( needs map[string][]string , name string , seen []string ) ( place int ) {
	for _ , one := range seen {
		if one == name { return }
	}
	seen = append( seen , name )
	for _ , before := range needs[ name ] {
		if found := 1 + outsideQueuePlace( needs , before , seen ); found > place { place = found }
	}
	return
}

// outsideWithoutPasswords: what restic says of a failure can name the password file.
func outsideWithoutPasswords( message string ) ( kept string ) {
	lines := []string{}
	for _ , line := range bayLines( message ) {
		if strings.Contains( strings.ToLower( line ) , "pass" ) == false { lines = append( lines , line ) }
	}
	kept = strings.TrimSpace( strings.Join( lines , "\n" ) )
	return
}
