package harvestpy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"time"
)

// conversionKillMemory is how long a document killed at its deadline is
// answered from memory instead of converted again. Hand-chosen: long enough
// that a research run's retries of one document (measured 15 minutes apart)
// never burn another worker on it, short enough that a lighter machine an
// hour later gets a fresh try.
const conversionKillMemory = time.Hour

// conversionKill is one remembered kill: when, and the error it answered.
type conversionKill struct {
	at  time.Time
	err error
}

// conversionVersion is the conversion code's identity: the harvester build's
// module version and the embedded converter.py's digest.
func conversionVersion() string {
	version := "unknown"
	if info, ok := debug.ReadBuildInfo(); ok {
		version = info.Main.Version
	}
	return version + "+" + sourceSHA256()
}

// conversionKillKey names one conversion: the input's bytes, every request
// option but its path, the configuration's PDF switches and the conversion
// code's version. An unreadable input, or one that is not a regular file (a
// FIFO's read would block outside every deadline), answers its error: nothing
// is remembered or looked up for it, and the conversion reports the failure.
func conversionKillKey(version string, runtime Runtime, request Request) (string, error) {
	input, err := os.Open(request.Path)
	if err != nil {
		return "", err
	}
	defer input.Close()
	if info, err := input.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("conversion kill key: %s is not a readable regular file", request.Path)
	}
	content := sha256.New()
	if _, err := io.Copy(content, input); err != nil {
		return "", err
	}
	request.Path = ""
	options, err := json.Marshal(struct {
		Request
		PDFOCR    bool   `json:"pdf_ocr"`
		PDFLayout bool   `json:"pdf_layout"`
		Version   string `json:"version"`
	}{request, runtime.PDFOCR, runtime.PDFLayout, version})
	if err != nil {
		return "", err
	}
	key := sha256.New()
	key.Write(content.Sum(nil))
	key.Write(options)
	return hex.EncodeToString(key.Sum(nil)), nil
}

// rememberedKill answers the kill of request's document within the last
// conversionKillMemory, as the error it answered then plus when it happened;
// nil when none is remembered, so the conversion runs. key is the request's
// conversionKillKey, computed here when the pool remembers any kill ("" when
// it remembers none or the input is unreadable).
func (converter *Converter) rememberedKill(request Request) (key string, err error) {
	pool := converter.pool
	pool.mu.Lock()
	remembers := len(pool.kills) > 0
	pool.mu.Unlock()
	if !remembers {
		return "", nil
	}
	key, keyErr := conversionKillKey(pool.version, converter.runtime, request)
	if keyErr != nil {
		return "", nil
	}
	now := pool.clock.Now()
	pool.mu.Lock()
	kill, found := pool.kills[key]
	pool.mu.Unlock()
	if !found || now.Sub(kill.at) >= conversionKillMemory {
		return key, nil
	}
	return key, fmt.Errorf("%w (killed at %s, %s ago; not run again: the same document with the same options "+
		"is answered from memory for %s after its kill)",
		kill.err, kill.at.UTC().Format(time.RFC3339), now.Sub(kill.at).Round(time.Second), conversionKillMemory)
}

// rememberKill records request's kill at its deadline (err is
// ErrConverterTimeout) under key, computing the key when the lookup did not,
// and forgets every kill older than conversionKillMemory.
func (converter *Converter) rememberKill(key string, request Request, err error) {
	if !errors.Is(err, ErrConverterTimeout) {
		return
	}
	pool := converter.pool
	if key == "" {
		var keyErr error
		if key, keyErr = conversionKillKey(pool.version, converter.runtime, request); keyErr != nil {
			return
		}
	}
	now := pool.clock.Now()
	pool.mu.Lock()
	defer pool.mu.Unlock()
	for old, kill := range pool.kills {
		if now.Sub(kill.at) >= conversionKillMemory {
			delete(pool.kills, old)
		}
	}
	pool.kills[key] = conversionKill{at: now, err: err}
}
