package repopool

// AUTOMATION_PRIVATE_FILES.md: the git-ignored files of an automation clone's private directory
// (test-data/private), read and written by a real Admin from the dashboard. Every operation is
// relative to a directory fd opened segment by segment with O_NOFOLLOW from the clone, so a
// symlinked segment (or one swapped after a check) can never lead outside the clone.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
)

// PrivateDir is the private directory of an automation project, relative to its project dir.
const PrivateDir = "test-data/private"

// Private file limits (decisions 2 and 3).
const (
	MaxPrivateFiles     = 50
	MaxPrivateFileBytes = 256 * 1024
)

var privateNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,59}$`)

// Typed refusals; the API maps them to status codes. None carries a value.
var (
	ErrPrivateName       = errors.New("invalid file name")
	ErrPrivateReadOnly   = errors.New("this file is a tracked template and cannot be changed")
	ErrPrivateNotFound   = errors.New("file not found")
	ErrPrivateNotRegular = errors.New("not a regular file")
	ErrPrivateTooLarge   = errors.New("file is larger than 256 KiB")
	ErrPrivateTooMany    = errors.New("too many files in the private directory")
	ErrPrivateNotIgnored = errors.New("this name is not git-ignored (or is tracked) in the automation repo")
	ErrPrivateDir        = errors.New("the private directory is missing or is not a plain directory")
	ErrPrivateOwner      = errors.New("could not hand the file to the executor user")
)

// PrivateFile describes one file of the private directory.
type PrivateFile struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified_at"`
	ReadOnly bool      `json:"read_only"`
}

// CheckPrivateName validates a file name (decision 2).
func CheckPrivateName(name string) error {
	if !privateNameRe.MatchString(name) || strings.Contains(name, "..") {
		return ErrPrivateName
	}
	return nil
}

// PrivateReadOnly reports whether a name is a tracked template (README.md, *.example.json).
func PrivateReadOnly(name string) bool {
	return name == "README.md" || strings.HasSuffix(name, ".example.json")
}

func tempName() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return ".tmp-" + hex.EncodeToString(b)
}
