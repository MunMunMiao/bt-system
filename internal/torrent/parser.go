package torrent

import (
	"bytes"
	"errors"
	"strings"

	"github.com/anacrolix/torrent/metainfo"
)

type File struct {
	Path string
	Size int64
}

type Meta struct {
	InfoHash    [20]byte
	InfoHashHex string
	Name        string
	Files       []File
	TotalSize   int64
	Private     bool
	Comment     *string
}

func Parse(data []byte) (*Meta, error) {
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return nil, err
	}
	infoHash := mi.HashInfoBytes()
	meta := &Meta{
		InfoHash:    infoHash,
		InfoHashHex: infoHash.HexString(),
		Name:        info.BestName(),
	}
	if info.Private != nil {
		meta.Private = *info.Private
	}
	if strings.TrimSpace(mi.Comment) != "" {
		comment := strings.TrimSpace(mi.Comment)
		meta.Comment = &comment
	}
	files := info.UpvertedFiles()
	if len(files) == 0 {
		return nil, errors.New("missing files")
	}
	for _, fi := range files {
		path := meta.Name
		if len(fi.Path) > 0 {
			path = strings.Join(fi.Path, "/")
		}
		meta.Files = append(meta.Files, File{Path: path, Size: fi.Length})
		meta.TotalSize += fi.Length
	}
	return meta, nil
}

func ParseMagnet(uri string) (metainfo.Magnet, error) {
	return metainfo.ParseMagnetUri(uri)
}
