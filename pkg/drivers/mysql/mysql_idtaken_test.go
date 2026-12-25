package mysql

import (
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestIDTaken(t *testing.T) {
	for message, want := range map[string]bool{
		"Duplicate entry '5' for key 'PRIMARY'":                                true, // 5.7, OceanBase
		"Duplicate entry '5' for key 'kine.PRIMARY'":                           true, // 8.0
		"Duplicate entry '/k-4' for key 'kine_name_prev_revision_uindex'":      false,
		"Duplicate entry '/k-4' for key 'kine.kine_name_prev_revision_uindex'": false,
	} {
		if got := idTaken(&mysql.MySQLError{Number: 1062, Message: message}); got != want {
			t.Errorf("%s: got %v, want %v", message, got, want)
		}
	}
}
