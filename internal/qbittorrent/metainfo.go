package qbittorrent

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const maxBencodeDepth = 64

type bencodeEntry struct {
	key string
	raw []byte
}

// InfoHashes holds the BitTorrent v1 (SHA-1) and truncated v2 (SHA-256[:20])
// hashes derived from the raw bencoded "info" dictionary, matching qBittorrent's
// 40-character lowercase hex torrent hash format.
type InfoHashes struct {
	V1 string
	V2 string
}

// ExtractInfoHashes validates metainfo and computes its BitTorrent v1/v2 info
// hashes without modifying the metainfo bytes.
func ExtractInfoHashes(metainfo []byte) (InfoHashes, error) {
	_, hashes, err := parseTopLevelBencode(metainfo)
	return hashes, err
}

// SetTorrentComment returns a copy of metainfo with its top-level "comment"
// set to comment (and any "comment.utf-8" removed), alongside the torrent's
// info hashes. All other top-level entries—including the "info" dictionary—are
// preserved byte-for-byte so the torrent info_hash never changes.
func SetTorrentComment(metainfo []byte, comment string) ([]byte, InfoHashes, error) {
	if comment == "" {
		return nil, InfoHashes{}, errors.New("torrent comment cannot be empty")
	}
	parsed, hashes, err := parseTopLevelBencode(metainfo)
	if err != nil {
		return nil, InfoHashes{}, err
	}

	entries := make([]bencodeEntry, 0, len(parsed)+1)
	for _, entry := range parsed {
		if entry.key != "comment" && entry.key != "comment.utf-8" {
			entries = append(entries, entry)
		}
	}

	commentEntry := fmt.Sprintf("7:comment%d:%s", len(comment), comment)
	entries = append(entries, bencodeEntry{key: "comment", raw: []byte(commentEntry)})
	slices.SortStableFunc(entries, func(a, b bencodeEntry) int {
		return strings.Compare(a.key, b.key)
	})

	var out bytes.Buffer
	out.Grow(len(metainfo) + len(commentEntry))
	out.WriteByte('d')
	for _, entry := range entries {
		out.Write(entry.raw)
	}
	out.WriteByte('e')
	return out.Bytes(), hashes, nil
}

func parseTopLevelBencode(metainfo []byte) ([]bencodeEntry, InfoHashes, error) {
	if len(metainfo) < 2 || metainfo[0] != 'd' {
		return nil, InfoHashes{}, errors.New("torrent metainfo must be a bencoded dictionary")
	}

	var entries []bencodeEntry
	seenKeys := make(map[string]bool)
	var infoRaw []byte
	pos := 1
	for pos < len(metainfo) && metainfo[pos] != 'e' {
		start := pos
		key, next, err := readBencodeString(metainfo, pos)
		if err != nil {
			return nil, InfoHashes{}, fmt.Errorf("read metainfo key at %d: %w", pos, err)
		}
		if seenKeys[key] {
			return nil, InfoHashes{}, fmt.Errorf("torrent metainfo has duplicate top-level key %q", key)
		}
		seenKeys[key] = true
		end, err := skipBencodeValue(metainfo, next, 0)
		if err != nil {
			return nil, InfoHashes{}, fmt.Errorf("read metainfo value for %q: %w", key, err)
		}
		if key == "info" {
			if next >= len(metainfo) || metainfo[next] != 'd' {
				return nil, InfoHashes{}, errors.New("torrent metainfo info value must be a dictionary")
			}
			infoRaw = metainfo[next:end]
		}
		entries = append(entries, bencodeEntry{key: key, raw: metainfo[start:end]})
		pos = end
	}
	if pos != len(metainfo)-1 || metainfo[pos] != 'e' {
		return nil, InfoHashes{}, errors.New("torrent metainfo has trailing or truncated bytes")
	}
	if len(infoRaw) == 0 {
		return nil, InfoHashes{}, errors.New("torrent metainfo missing info dictionary")
	}

	v1 := sha1.Sum(infoRaw)
	v2 := sha256.Sum256(infoRaw)
	hashes := InfoHashes{
		V1: hex.EncodeToString(v1[:]),
		V2: hex.EncodeToString(v2[:20]),
	}
	return entries, hashes, nil
}

func skipBencodeValue(data []byte, pos, depth int) (int, error) {
	if depth > maxBencodeDepth {
		return 0, errors.New("bencode nesting exceeds limit")
	}
	if pos >= len(data) {
		return 0, errors.New("unexpected end of bencode value")
	}
	switch data[pos] {
	case 'i':
		end := bytes.IndexByte(data[pos+1:], 'e')
		if end <= 0 {
			return 0, errors.New("unterminated or empty bencode integer")
		}
		num := data[pos+1 : pos+1+end]
		if num[0] == '+' {
			return 0, fmt.Errorf("invalid bencode integer %q", num)
		}
		if _, err := strconv.ParseInt(string(num), 10, 64); err != nil {
			return 0, fmt.Errorf("invalid bencode integer %q", num)
		}
		return pos + 1 + end + 1, nil
	case 'l':
		pos++
		for pos < len(data) && data[pos] != 'e' {
			var err error
			pos, err = skipBencodeValue(data, pos, depth+1)
			if err != nil {
				return 0, err
			}
		}
		if pos >= len(data) || data[pos] != 'e' {
			return 0, errors.New("unterminated bencode list")
		}
		return pos + 1, nil
	case 'd':
		pos++
		for pos < len(data) && data[pos] != 'e' {
			var err error
			_, pos, err = skipBencodeString(data, pos)
			if err != nil {
				return 0, err
			}
			pos, err = skipBencodeValue(data, pos, depth+1)
			if err != nil {
				return 0, err
			}
		}
		if pos >= len(data) || data[pos] != 'e' {
			return 0, errors.New("unterminated bencode dictionary")
		}
		return pos + 1, nil
	default:
		_, next, err := skipBencodeString(data, pos)
		return next, err
	}
}

func readBencodeString(data []byte, pos int) (string, int, error) {
	start, next, err := skipBencodeString(data, pos)
	if err != nil {
		return "", 0, err
	}
	return string(data[start:next]), next, nil
}

func skipBencodeString(data []byte, pos int) (int, int, error) {
	colon := bytes.IndexByte(data[pos:], ':')
	if colon <= 0 {
		return 0, 0, errors.New("invalid bencode string length")
	}
	for _, b := range data[pos : pos+colon] {
		if b < '0' || b > '9' {
			return 0, 0, errors.New("invalid bencode string length")
		}
	}
	length, err := strconv.Atoi(string(data[pos : pos+colon]))
	if err != nil || length < 0 {
		return 0, 0, errors.New("invalid bencode string length")
	}
	start := pos + colon + 1
	if length > len(data)-start {
		return 0, 0, errors.New("bencode string exceeds input length")
	}
	return start, start + length, nil
}
