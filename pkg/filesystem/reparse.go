package filesystem

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"
)

const (
	ioReparseTagMountPoint        = 0xA0000003
	maximumReparseDataBufferBytes = 16 * 1024
	// reparse header: ReparseTag (4) + ReparseDataLength (2) + Reserved (2).
	reparseHeaderBytes = 8
	// mount point fields: substitute/print name offsets and lengths (4 x 2).
	mountPointFieldBytes = 8
)

// encodeMountPointReparseBuffer builds the REPARSE_DATA_BUFFER that
// FSCTL_SET_REPARSE_POINT expects for a directory junction to the absolute
// Windows path target. The substitute name is the NT path (\??\C:\...) and
// the print name is the plain path; both are NUL terminated, as mklink /J
// writes them, with lengths that exclude the terminators.
//
// The encoder is platform neutral so its layout can be tested everywhere.
func encodeMountPointReparseBuffer(target string) ([]byte, error) {
	target = strings.TrimPrefix(target, `\\?\`)
	if len(target) < 3 || target[1] != ':' || target[2] != '\\' {
		return nil, fmt.Errorf("junction target %q must be an absolute drive path", target)
	}

	substitute := utf16.Encode([]rune(`\??\` + target))
	printName := utf16.Encode([]rune(target))
	substituteBytes := len(substitute) * 2
	printBytes := len(printName) * 2
	pathBytes := substituteBytes + 2 + printBytes + 2
	dataBytes := mountPointFieldBytes + pathBytes
	total := reparseHeaderBytes + dataBytes
	if total > maximumReparseDataBufferBytes {
		return nil, fmt.Errorf("junction target %q is too long", target)
	}

	buf := make([]byte, total)
	binary.LittleEndian.PutUint32(buf[0:], ioReparseTagMountPoint)
	binary.LittleEndian.PutUint16(buf[4:], uint16(dataBytes))
	binary.LittleEndian.PutUint16(buf[6:], 0)
	binary.LittleEndian.PutUint16(buf[8:], 0)                          // SubstituteNameOffset
	binary.LittleEndian.PutUint16(buf[10:], uint16(substituteBytes))   // SubstituteNameLength
	binary.LittleEndian.PutUint16(buf[12:], uint16(substituteBytes+2)) // PrintNameOffset
	binary.LittleEndian.PutUint16(buf[14:], uint16(printBytes))        // PrintNameLength
	offset := reparseHeaderBytes + mountPointFieldBytes
	for _, unit := range substitute {
		binary.LittleEndian.PutUint16(buf[offset:], unit)
		offset += 2
	}
	offset += 2 // NUL terminator
	for _, unit := range printName {
		binary.LittleEndian.PutUint16(buf[offset:], unit)
		offset += 2
	}
	return buf, nil
}
