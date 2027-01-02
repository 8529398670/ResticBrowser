package models

import (
	json "encoding/json"
	testing "testing"
)

func TestAnEmptyThemeListOfTheRustVersionIsNoList( t *testing.T ) {
	for raw , wanted := range map[ string ]bool{ `{"themes":[]}`: false , `{"themes":null}`: false , `{}`: false , `{"themes":[{"id":"a"}]}`: true } {
		user := &User{}
		if err := json.Unmarshal( []byte( raw ) , user ); err != nil { t.Fatal( err ) }
		if user.HasOwnThemes() != wanted { t.Errorf( "%s: %v" , raw , user.HasOwnThemes() ) }
	}
}
