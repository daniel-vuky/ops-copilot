package stacks

// FileName is one of the eight file names a stack upload accepts (ADR
// 0001 §11, ADR 0016 decision 3). The stored and logged name is always one
// of these constants, never the client's string.
type FileName string

// The accepted file names.
const (
	ComposerLock FileName = "composer.lock"
	ComposerJSON FileName = "composer.json"
	PackageLock  FileName = "package-lock.json"
	PackageJSON  FileName = "package.json"
	PnpmLock     FileName = "pnpm-lock.yaml"
	YarnLock     FileName = "yarn.lock"
	GoMod        FileName = "go.mod"
	Requirements FileName = "requirements.txt"
)

// FileNames lists the accepted names, in the order the screen and the
// refusal message name them.
var FileNames = []FileName{
	ComposerLock, ComposerJSON, PackageLock, PackageJSON, PnpmLock, YarnLock, GoMod, Requirements,
}

// LookupFileName returns the accepted name equal to client byte for byte,
// or false. client is the multipart part's file name as Part.FileName
// gives it, already a base name, so an upload named "../package.json"
// arrives as "package.json". LookupFileName itself trims, folds and cleans
// nothing: "Package.json" is refused, and so is a name with a directory if
// a caller passes one.
func LookupFileName(client string) (FileName, bool) {
	for _, f := range FileNames {
		if string(f) == client {
			return f, true
		}
	}
	return "", false
}

// Ecosystem returns the ecosystem f's packages belong to, or "" for a
// name that is not accepted.
func (f FileName) Ecosystem() Ecosystem {
	switch f {
	case ComposerLock, ComposerJSON:
		return Packagist
	case PackageLock, PackageJSON, PnpmLock, YarnLock:
		return Npm
	case GoMod:
		return Go
	case Requirements:
		return PyPI
	}
	return ""
}

// Manifest reports whether f is a manifest, whose versions may be guessed
// from ranges (ADR 0016 decision 5), rather than a lockfile or go.mod.
func (f FileName) Manifest() bool {
	switch f {
	case ComposerJSON, PackageJSON, Requirements:
		return true
	}
	return false
}
