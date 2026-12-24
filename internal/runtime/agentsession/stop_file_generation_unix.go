//go:build !windows

package agentsession

import (
	"os"
	"reflect"
	"strconv"
	"syscall"
	"time"
)

// fileChangeTime is the inode change time, which a tool that restores
// modification times cannot set.
func fileChangeTime(info os.FileInfo) time.Time {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat != nil {
		if change, ok := statChangeTime(stat); ok {
			return time.Unix(change.Unix())
		}
	}
	return info.ModTime()
}

func platformFileGeneration(_ string, info os.FileInfo) (string, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return "", false
	}
	change, ok := statChangeTime(stat)
	if !ok {
		return "", false
	}
	generation := make([]byte, 0, 96)
	generation = append(generation, "dev="...)
	generation = appendInteger(generation, stat.Dev)
	generation = append(generation, ";ino="...)
	generation = appendInteger(generation, stat.Ino)
	generation = append(generation, ";change="...)
	generation = appendInteger(generation, change.Sec)
	generation = append(generation, ':')
	generation = appendInteger(generation, change.Nsec)
	return string(generation), true
}

// platformGenerationUnchanged reports whether two observations of one open
// file have the same platform generation, or both have none.
func platformGenerationUnchanged(_ string, before, after os.FileInfo) bool {
	beforeStat, beforeOK := before.Sys().(*syscall.Stat_t)
	afterStat, afterOK := after.Sys().(*syscall.Stat_t)
	if !beforeOK || !afterOK || beforeStat == nil || afterStat == nil {
		return beforeOK == afterOK && (beforeStat == nil) == (afterStat == nil)
	}
	beforeChange, beforeOK := statChangeTime(beforeStat)
	afterChange, afterOK := statChangeTime(afterStat)
	if !beforeOK || !afterOK {
		return beforeOK == afterOK
	}
	return beforeStat.Dev == afterStat.Dev && beforeStat.Ino == afterStat.Ino && *beforeChange == *afterChange
}

// appendInteger formats a stat field, whose width and sign differ between
// Unix systems.
func appendInteger[T int32 | int64 | uint32 | uint64](text []byte, value T) []byte {
	if value < 0 {
		return strconv.AppendInt(text, int64(value), 10)
	}
	return strconv.AppendUint(text, uint64(value), 10)
}

// statChangeTime reads the inode change time, whose field name differs
// between Unix systems.
func statChangeTime(stat *syscall.Stat_t) (*syscall.Timespec, bool) {
	value := reflect.ValueOf(stat).Elem()
	for _, name := range [...]string{"Ctim", "Ctimespec"} {
		if field := value.FieldByName(name); field.IsValid() {
			change, ok := field.Addr().Interface().(*syscall.Timespec)
			return change, ok
		}
	}
	return nil, false
}
