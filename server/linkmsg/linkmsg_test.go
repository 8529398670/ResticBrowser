package linkmsg

import (
	reflect "reflect"
	testing "testing"
)

func TestACodeComesBackWithSpacesInIt( t *testing.T ) {
	join := &Join{ Reach: Reach{ ID: "a" , Name: "Home" , Addresses: []string{ "10.0.0.5:32653" } } , Token: "secret" }
	code := join.Code()
	read , ok := FromCode( " " + code[ :9 ] + "\n " + code[ 9: ] )
	if ok == false || reflect.DeepEqual( read , join ) == false { t.Fatalf( "got %+v, %v" , read , ok ) }
	for _ , wrong := range []string{ "" , "rbl1.%%" , "rbl2." + code[ 5: ] } {
		if _ , ok = FromCode( wrong ); ok { t.Errorf( "%q was taken for a code" , wrong ) }
	}
}
