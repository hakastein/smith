package journal

import (
	"bytes"
	"fmt"
	"io"
	"os"
)

// Lines возвращает целые строки файла с байта from и смещение после последней из них.
func Lines(path string, from int64) ([][]byte, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, from, err
	}
	if info.Size() < from {
		return nil, from, fmt.Errorf("%s: файл короче прочитанного: %d байт, прочитано %d", path, info.Size(), from)
	}
	data, err := io.ReadAll(io.NewSectionReader(f, from, info.Size()-from))
	if err != nil {
		return nil, from, err
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	if end == 0 {
		return nil, from, nil
	}
	return bytes.Split(data[:end-1], []byte("\n")), from + int64(end), nil
}
