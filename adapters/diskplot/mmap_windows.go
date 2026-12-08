//go:build windows

package diskplot

import (
	"errors"
	"os"
)

// No mapping on Windows: BlockRef returns nil and sealing falls back to ReadBlock.
func mmapFile(*os.File, int) ([]byte, error) { return nil, errors.New("diskplot: mmap unsupported") }

func munmapFile([]byte) {}
