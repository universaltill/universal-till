package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/releasesig"
)

// ErrSignature marks a release refused because its checksums.txt signature
// is missing, malformed, by an unknown key or wrong (ADR-0178). The follow
// loop maps it to failed:signature.
var ErrSignature = errors.New("release signature check failed")

// sums maps an asset name to its lowercase SHA-256 from checksums.txt.
type sums map[string]string

func (s sums) lookup(name string) (string, error) {
	if h, ok := s[name]; ok {
		return h, nil
	}
	return "", fmt.Errorf("checksum not found for %s", name)
}

// httpStatusError is a release asset answered with a non-200 status.
type httpStatusError struct{ code int }

func (e *httpStatusError) Error() string { return fmt.Sprintf("HTTP %d", e.code) }

// fetchAsset reads a release asset, capped at limit bytes, with the
// resilient retries of fetchSmall (ut-docs#7793).
func fetchAsset(ctx context.Context, url string, limit int64) ([]byte, error) {
	return fetchSmall(ctx, StepChecksums, url, "", limit)
}

// verifiedChecksums is the one integrity root for every install path: it
// fetches the release's checksums.txt and, when this build carries release
// keys (buildinfo.ReleasePublicKeys), refuses it unless checksums.txt.sig is
// a valid signature over those exact bytes (ADR-0178). It runs before the
// artifact is downloaded. With no keys stamped it is dormant and only
// parses the file, as before.
func verifiedChecksums(ctx context.Context, rel *ghRelease) (sums, error) {
	s, _, _, err := fetchVerifiedChecksums(ctx, rel)
	return s, err
}

// fetchVerifiedChecksums also returns the exact bytes it verified, which a
// staged release keeps so the install can check them again offline.
func fetchVerifiedChecksums(ctx context.Context, rel *ghRelease) (sums, []byte, []byte, error) {
	log := logging.L()
	version := strings.TrimPrefix(rel.TagName, "v")
	sumsURL, sigURL := "", ""
	for _, a := range rel.Assets {
		switch a.Name {
		case "checksums.txt":
			sumsURL = a.URL
		case releasesig.SigAsset:
			sigURL = a.URL
		}
	}
	// Fail closed: every real release ships checksums.txt (.goreleaser.yaml
	// name_template), so a release without one only ever means a broken or
	// tampered release — never install unverified.
	if sumsURL == "" {
		return nil, nil, nil, fmt.Errorf("release v%s has no checksums.txt — refusing to install an unverified update", version)
	}
	body, err := fetchAsset(ctx, sumsURL, 1<<20)
	if err != nil {
		// Dormant behaviour is unchanged: a non-200 answer used to be parsed
		// as a body with no entry, i.e. "checksum not found" (failed:checksum).
		// Transport errors stay as they were (*url.Error, failed:network).
		var se *httpStatusError
		if errors.As(err, &se) {
			// Keep the StepError (step, tries, transient) and only its text.
			var step *StepError
			if errors.As(err, &step) {
				step.Err = fmt.Errorf("checksum not found for v%s: checksums.txt answered %v", version, se)
				return nil, nil, nil, step
			}
			return nil, nil, nil, fmt.Errorf("checksum not found for v%s: checksums.txt answered %v", version, err)
		}
		return nil, nil, nil, err
	}

	if buildinfo.ReleasePublicKeys == "" {
		log.Infof("self-update: release metadata not signature-checked (no release key compiled in)")
		return parseSums(body), body, nil, nil
	}
	var sig []byte
	if sigURL != "" {
		sig, err = fetchAsset(ctx, sigURL, 16<<10+1)
		if err != nil {
			// Only a missing asset (404) is evidence against the release. A
			// transport error or 5xx/other status is an outage, not tampering:
			// return it unwrapped so it takes the network/transient code path.
			var se *httpStatusError
			if errors.As(err, &se) {
				if se.code == http.StatusNotFound {
					return nil, nil, nil, fmt.Errorf("%w: release v%s has no %s (HTTP 404)", ErrSignature, version, releasesig.SigAsset)
				}
				return nil, nil, nil, fmt.Errorf("download release signature: %w", err)
			}
			return nil, nil, nil, err
		}
	}
	if err := checkSignature(version, body, sig); err != nil {
		return nil, nil, nil, err
	}
	return parseSums(body), body, sig, nil
}

// checkSignature refuses checksums.txt bytes that the compiled release keys
// did not sign (ADR-0178). Only called when keys are compiled in.
func checkSignature(version string, body, sig []byte) error {
	log := logging.L()
	keys, err := releasesig.ParseKeys(buildinfo.ReleasePublicKeys)
	if err != nil || len(keys) == 0 {
		if err == nil {
			err = errors.New("no keys")
		}
		log.Errorf("[selfupdate] compiled release key list is unusable: %v", err)
		return fmt.Errorf("%w: compiled release key unusable: %v", ErrSignature, err)
	}
	if len(sig) == 0 {
		return fmt.Errorf("%w: release v%s has no %s", ErrSignature, version, releasesig.SigAsset)
	}
	id, err := releasesig.Verify(keys, body, sig)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSignature, err)
	}
	log.Infof("[selfupdate] release v%s signature verified (key %s)", version, id)
	return nil
}

func parseSums(body []byte) sums {
	s := sums{}
	for _, line := range strings.Split(string(body), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 {
			if _, dup := s[f[1]]; !dup {
				s[f[1]] = strings.ToLower(f[0])
			}
		}
	}
	return s
}
