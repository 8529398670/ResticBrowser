// Package refusal is an error a route answers as it is, with its status and
// code, rather than as a 500. Any package may return one: it depends on nothing.
package refusal

import (
	fmt "fmt"
	http "net/http"
)

// CodeUnavailable says something this needs is not there now, such as a drive.
const CodeUnavailable = "unavailable"

// Refusal is an answer that is not a success. Code is empty where the status
// says it all; Field is the request field it is about, if it is about one.
type Refusal struct {
	Status  int
	Code    string
	Message string
	Field   string
	// RetryAfter is how many seconds to wait before asking again, if that is known.
	RetryAfter int
}

func ( refusal *Refusal ) Error() ( text string ) {
	text = refusal.Message
	return
}

func ( refusal *Refusal ) HTTPStatus() ( status int ) {
	status = refusal.Status
	return
}

func ( refusal *Refusal ) HTTPCode() ( code string ) {
	code = refusal.Code
	return
}

// HTTPField is the request field it is about.
func ( refusal *Refusal ) HTTPField() ( field string ) {
	field = refusal.Field
	return
}

// HTTPRetryAfter is the seconds of its Retry-After header, or 0.
func ( refusal *Refusal ) HTTPRetryAfter() ( seconds int ) {
	seconds = refusal.RetryAfter
	return
}

// With is a refusal with any status. The status says its code.
func With( status int , format string , values ...any ) ( err error ) {
	return build( status , "" , format , values )
}

func build( status int , code string , format string , values []any ) ( err error ) {
	message := format
	if len( values ) > 0 { message = fmt.Sprintf( format , values... ) }
	err = &Refusal{ Status: status , Code: code , Message: message }
	return
}

func Invalid( format string , values ...any ) ( err error ) {
	return build( http.StatusBadRequest , "invalid" , format , values )
}

// InvalidField is a 400 about one request field.
func InvalidField( field string , format string , values ...any ) ( err error ) {
	err = build( http.StatusBadRequest , "invalid" , format , values )
	err.( *Refusal ).Field = field
	return
}

func Forbidden( code string , format string , values ...any ) ( err error ) {
	return build( http.StatusForbidden , code , format , values )
}

func NotFound( format string , values ...any ) ( err error ) {
	return build( http.StatusNotFound , "not_found" , format , values )
}

func Conflict( format string , values ...any ) ( err error ) {
	return build( http.StatusConflict , "conflict" , format , values )
}

// Unavailable is a 503 whose words reach the caller.
func Unavailable( format string , values ...any ) ( err error ) {
	return build( http.StatusServiceUnavailable , CodeUnavailable , format , values )
}
