package lists

import (
	"os"
	"path/filepath"
)

// BuildFile reads the database in the file source, gzipped or not, and writes each of its lists
// into dir as the file <name>.geoip, a blob. It creates dir if there is none and overwrites
// files that are there. It returns the source's format and the lists in the order of their
// names.
//
// An empty f is guessed from source's name: .dat is [FormatV2flyGeoIP] and .csv [FormatDBIPCSV],
// each with or without .gz after it. only names the lists to build, in lowercase; empty builds
// all of them. One that the source doesn't have is [ErrUnknownName], and nothing is written.
// If a file can't be written, the ones before it stay.
func BuildFile(source string, f Format, only []string, dir string) (Format, []List, error) {
	if f == "" {
		var err error
		if f, err = formatFromPath(source); err != nil {
			return "", nil, err
		}
	}
	file, err := os.Open(source)
	if err != nil {
		return "", nil, err
	}
	imported, err := importLists(file, f, only)
	_ = file.Close()
	if err != nil {
		return "", nil, err
	}
	built := buildAll(imported)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, err
	}
	for _, l := range built {
		if err := os.WriteFile(filepath.Join(dir, l.Name+".geoip"), l.Blob, 0o644); err != nil {
			return "", nil, err
		}
	}
	return f, built, nil
}
