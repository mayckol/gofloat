package httpx

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/mayckol/gofloat/pkg/apperr"
)

var errIfMatchMissing = &HTTPError{
	Status: http.StatusPreconditionRequired, Code: "precondition.required",
	Detail: "This request needs an If-Match header with the ETag of the resource.",
}

// IfMatch returns the version the If-Match header of r names, as the ETag "<version>" sent it.
// A missing header is a 428. A value that is not one quoted version names no version the resource can
// have, so it is a 412, like a stale one.
func IfMatch(r *http.Request) (int64, error) {
	value := r.Header.Get("If-Match")
	if value == "" {
		return 0, errIfMatchMissing
	}
	unquoted, quoted := strings.CutPrefix(value, `"`)
	unquoted, closed := strings.CutSuffix(unquoted, `"`)
	version, err := strconv.ParseInt(unquoted, 10, 64)
	if !quoted || !closed || err != nil || version < 1 || strconv.FormatInt(version, 10) != unquoted {
		return 0, apperr.ErrPreconditionFailed
	}
	return version, nil
}
