package qbittorrent

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestSetTorrentCommentReplacesLegacyAndPreservesInfoHash(t *testing.T) {
	t.Parallel()
	// Include binary bytes in pieces and both comment and comment.utf-8.
	infoRaw := append([]byte("d6:lengthi1234e4:name4:test6:pieces20:"), bytes.Repeat([]byte{0x00, 'e', ':', 0xff}, 5)...)
	infoRaw = append(infoRaw, 'e')
	wantHash := sha1.Sum(infoRaw)
	wantV2 := sha256.Sum256(infoRaw)

	var raw bytes.Buffer
	raw.WriteString("d8:announce15:https://a/b?c=1")
	raw.WriteString("7:comment14:TorrenTGui.ORG")
	raw.WriteString("13:comment.utf-814:TorrenTGui.ORG")
	raw.WriteString("13:creation datei1418983140e")
	raw.WriteString("4:info")
	raw.Write(infoRaw)
	raw.WriteByte('e')

	got, hashes, err := SetTorrentComment(raw.Bytes(), "110117")
	if err != nil {
		t.Fatalf("SetTorrentComment: %v", err)
	}
	if hashes.V1 != hex.EncodeToString(wantHash[:]) || hashes.V2 != hex.EncodeToString(wantV2[:20]) {
		t.Fatalf("hashes = %+v, want v1=%x v2=%x", hashes, wantHash, wantV2[:20])
	}
	if !bytes.Contains(got, []byte("7:comment6:110117")) {
		t.Fatalf("missing stamped comment in %q", got)
	}
	if bytes.Contains(got, []byte("TorrenTGui.ORG")) || bytes.Contains(got, []byte("comment.utf-8")) {
		t.Fatalf("legacy comment survived in %q", got)
	}
	idx := bytes.Index(got, []byte("4:info"))
	if idx < 0 {
		t.Fatalf("missing info dictionary in %q", got)
	}
	gotInfo := got[idx+len("4:info") : len(got)-1]
	if gotHash := sha1.Sum(gotInfo); gotHash != wantHash {
		t.Fatalf("info_hash changed: got %x, want %x", gotHash, wantHash)
	}
}

func TestSetTorrentCommentInsertsInSortedOrderWhenAbsent(t *testing.T) {
	t.Parallel()
	raw := []byte("d8:announce1:a13:creation datei1e4:infod4:name1:xee")
	got, _, err := SetTorrentComment(raw, "1303667")
	if err != nil {
		t.Fatalf("SetTorrentComment: %v", err)
	}
	want := []byte("d8:announce1:a7:comment7:130366713:creation datei1e4:infod4:name1:xee")
	if !bytes.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestExtractInfoHashesMatchesSetTorrentComment(t *testing.T) {
	t.Parallel()
	raw := []byte("d8:announce1:a4:infod4:name1:xee")
	got, err := ExtractInfoHashes(raw)
	if err != nil {
		t.Fatalf("ExtractInfoHashes: %v", err)
	}
	_, want, err := SetTorrentComment(raw, "42")
	if err != nil {
		t.Fatalf("SetTorrentComment: %v", err)
	}
	if got != want {
		t.Fatalf("ExtractInfoHashes = %+v, want %+v", got, want)
	}
	if _, err := ExtractInfoHashes([]byte("not-bencode")); err == nil {
		t.Fatal("expected error for invalid bencode")
	}
}

func TestSetTorrentCommentRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		data    []byte
		comment string
	}{
		{"empty comment", []byte("d4:infod4:name1:xee"), ""},
		{"not dict", []byte("l1:ae"), "1"},
		{"missing info", []byte("d7:comment1:ae"), "1"},
		{"info not dict", []byte("d4:infoi1ee"), "1"},
		{"duplicate info key", []byte("d4:infod4:name1:xe4:infod4:name1:yee"), "1"},
		{"signed string len", []byte("d+4:infod4:name1:xee"), "1"},
		{"signed positive int", []byte("d4:infod1:ai+1eee"), "1"},
		{"trailing bytes", []byte("d4:infod4:name1:xeeextra"), "1"},
		{"truncated", []byte("d4:infod4:name1:x"), "1"},
	} {
		if _, _, err := SetTorrentComment(tc.data, tc.comment); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}
}
