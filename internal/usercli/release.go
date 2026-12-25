package usercli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"reconc.dev/reconc/buildprovenance"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/releaseauth"
	"reconc.dev/reconc/internal/semver"
)

const (
	releaseRepository       = "Christopher-Schulze/reconc"
	releaseAPIBase          = "https://api.github.com/repos/Christopher-Schulze/reconc"
	releaseDownloadBase     = "https://github.com/Christopher-Schulze/reconc/releases/download"
	releaseManifestName     = "release-manifest.json"
	releaseChecksumsName    = "SHA256SUMS"
	releaseManifestFormat   = "reconc.release/v1"
	maxReleaseMetadataBytes = 2 << 20
	maxReleaseAssets        = 128
	maxReleaseDirEntries    = 512
)

var (
	// lifecycleHTTPClient has no total timeout: it would also cap reading a
	// binary body, failing every update on a slow link. Metadata requests
	// carry releaseMetadataTimeout, and binary downloads end only when the
	// command context does or no byte arrives for releaseDownloadIdleTimeout.
	lifecycleHTTPClient = &http.Client{
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) > 5 {
				return errors.New("release download exceeded five redirects")
			}
			if request.URL.Scheme != "https" {
				return errors.New("release download redirected outside HTTPS")
			}
			return nil
		},
	}
)

// releasePublicKey is replaced only by tests.
var releasePublicKey = releaseauth.PublicKey

var (
	releaseMetadataTimeout     = 2 * time.Minute
	releaseDownloadIdleTimeout = time.Minute
)

type ReleaseAsset struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	URL    string `json:"-"`
}

type ReleaseManifest struct {
	FormatVersion string         `json:"format_version"`
	Repository    string         `json:"repository"`
	Tag           string         `json:"tag"`
	Version       string         `json:"version"`
	Prerelease    bool           `json:"prerelease"`
	Assets        []ReleaseAsset `json:"assets"`
}

type selectedRelease struct {
	manifest ReleaseManifest
	asset    ReleaseAsset
	localDir string
	channel  Channel
}

type githubAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type githubRelease struct {
	TagName    string        `json:"tag_name"`
	Draft      bool          `json:"draft"`
	Prerelease bool          `json:"prerelease"`
	Assets     []githubAsset `json:"assets"`
}

type semanticVersion = semver.Version

func selectRelease(ctx context.Context, request UpdateRequest) (selectedRelease, error) {
	channel, err := selectedChannel(request)
	if err != nil {
		return selectedRelease{}, err
	}
	if !supportedDirectTarget() {
		return selectedRelease{}, fmt.Errorf("unsupported direct release target %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if strings.TrimSpace(request.FromDir) != "" {
		return selectLocalRelease(request.FromDir, request.Version, channel)
	}
	return selectOnlineRelease(ctx, request.Version, channel)
}

func selectedChannel(request UpdateRequest) (Channel, error) {
	version := strings.TrimSpace(request.Version)
	if version == "" {
		return ChannelStable, nil
	}
	if _, err := parseSemanticVersion(version); err != nil {
		return "", fmt.Errorf("invalid exact version: %w", err)
	}
	return ChannelExact, nil
}

func selectOnlineRelease(ctx context.Context, exact string, channel Channel) (selectedRelease, error) {
	release, err := discoverOnlineRelease(ctx, strings.TrimSpace(exact), channel)
	if err != nil {
		return selectedRelease{}, err
	}
	version, err := versionFromTag(release.TagName)
	if err != nil {
		return selectedRelease{}, err
	}
	if err := validateReleaseClass(version, release.Draft, release.Prerelease, channel); err != nil {
		return selectedRelease{}, err
	}
	assetName := targetArtifact(version)
	asset, manifestAsset, checksumAsset, err := githubAssets(release, assetName)
	if err != nil {
		return selectedRelease{}, err
	}
	manifestBody, err := downloadBounded(ctx, manifestAsset.BrowserDownloadURL, maxReleaseMetadataBytes)
	if err != nil {
		return selectedRelease{}, fmt.Errorf("download release manifest: %w", err)
	}
	if int64(len(manifestBody)) != manifestAsset.Size {
		return selectedRelease{}, errors.New("release manifest size does not match GitHub metadata")
	}
	manifest, err := decodeReleaseManifest(manifestBody)
	if err != nil {
		return selectedRelease{}, err
	}
	if manifest.Tag != release.TagName || manifest.Version != version || manifest.Prerelease != release.Prerelease {
		return selectedRelease{}, errors.New("release manifest disagrees with GitHub release identity")
	}
	if err := validateOnlineInventory(release, manifest); err != nil {
		return selectedRelease{}, err
	}
	checksums, err := downloadBounded(ctx, checksumAsset.BrowserDownloadURL, maxReleaseMetadataBytes)
	if err != nil {
		return selectedRelease{}, fmt.Errorf("download SHA256SUMS: %w", err)
	}
	if int64(len(checksums)) != checksumAsset.Size {
		return selectedRelease{}, errors.New("SHA256SUMS size does not match GitHub metadata")
	}
	if err := validateChecksumInventory(manifest, manifestBody, checksums); err != nil {
		return selectedRelease{}, err
	}
	if err := verifyReleaseSignature(manifest, func(name string) ([]byte, error) {
		return downloadBounded(ctx, releaseDownloadBase+"/"+manifest.Tag+"/"+name, releaseauth.MaxSignatureBytes)
	}); err != nil {
		return selectedRelease{}, err
	}
	selected, ok := releaseAssetByName(manifest, assetName)
	if !ok || selected.Size != asset.Size {
		return selectedRelease{}, errors.New("target asset disagrees with the strict release manifest")
	}
	selected.URL = asset.BrowserDownloadURL
	return selectedRelease{manifest: manifest, asset: selected, channel: channel}, nil
}

func discoverOnlineRelease(ctx context.Context, exact string, channel Channel) (githubRelease, error) {
	switch channel {
	case ChannelStable:
		var release githubRelease
		if err := getJSON(ctx, releaseAPIBase+"/releases/latest", &release); err != nil {
			return githubRelease{}, err
		}
		return release, nil
	case ChannelExact:
		var release githubRelease
		tag := "reconc-v" + exact
		if err := getJSON(ctx, releaseAPIBase+"/releases/tags/"+url.PathEscape(tag), &release); err != nil {
			return githubRelease{}, err
		}
		return release, nil
	default:
		return githubRelease{}, fmt.Errorf("unsupported release channel %q", channel)
	}
}

func getJSON(ctx context.Context, endpoint string, target interface{}) error {
	body, err := downloadBounded(ctx, endpoint, maxReleaseMetadataBytes)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode GitHub release response: %w", err)
	}
	if err := requireJSONEOF(decoder); err != nil {
		return fmt.Errorf("decode GitHub release response: %w", err)
	}
	return nil
}

func downloadBounded(ctx context.Context, endpoint string, limit int64) ([]byte, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" {
		return nil, fmt.Errorf("release URL must be valid HTTPS: %q", endpoint)
	}
	ctx, cancel := context.WithTimeout(ctx, releaseMetadataTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "reconc-update")
	response, err := lifecycleHTTPClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, fmt.Errorf("release endpoint returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("release response exceeds %d bytes", limit)
	}
	return body, nil
}

func githubAssets(release githubRelease, target string) (githubAsset, githubAsset, githubAsset, error) {
	var targetAsset, manifestAsset, checksumsAsset githubAsset
	if len(release.Assets) > maxReleaseAssets {
		return targetAsset, manifestAsset, checksumsAsset, fmt.Errorf("release has more than %d assets", maxReleaseAssets)
	}
	targetCount := 0
	manifestCount := 0
	checksumCount := 0
	seen := map[string]struct{}{}
	for _, asset := range release.Assets {
		if _, exists := seen[asset.Name]; exists {
			return targetAsset, manifestAsset, checksumsAsset, fmt.Errorf("release contains duplicate asset %q", asset.Name)
		}
		seen[asset.Name] = struct{}{}
		expectedURL := releaseDownloadBase + "/" + release.TagName + "/" + asset.Name
		if asset.BrowserDownloadURL != expectedURL {
			return targetAsset, manifestAsset, checksumsAsset, fmt.Errorf("release asset %q has noncanonical immutable URL", asset.Name)
		}
		switch asset.Name {
		case target:
			targetAsset = asset
			targetCount++
		case releaseManifestName:
			manifestAsset = asset
			manifestCount++
		case releaseChecksumsName:
			checksumsAsset = asset
			checksumCount++
		}
	}
	if targetCount != 1 || manifestCount != 1 || checksumCount != 1 ||
		targetAsset.Size <= 0 || manifestAsset.Size <= 0 || checksumsAsset.Size <= 0 {
		return targetAsset, manifestAsset, checksumsAsset,
			fmt.Errorf("release must contain exactly one %s, %s, and %s", target, releaseManifestName, releaseChecksumsName)
	}
	return targetAsset, manifestAsset, checksumsAsset, nil
}

func selectLocalRelease(directory string, exact string, channel Channel) (selectedRelease, error) {
	absolute, err := filepath.Abs(strings.TrimSpace(directory))
	if err != nil {
		return selectedRelease{}, err
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return selectedRelease{}, fmt.Errorf("inspect local release directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return selectedRelease{}, errors.New("local release path must be a real directory")
	}
	manifest, manifestBody, err := loadReleaseManifest(filepath.Join(absolute, releaseManifestName))
	if err != nil {
		return selectedRelease{}, err
	}
	expectedChannel := channel
	if exact != "" {
		expectedChannel = ChannelExact
		if manifest.Version != exact {
			return selectedRelease{}, fmt.Errorf("local release version %s does not match requested %s", manifest.Version, exact)
		}
	}
	if err := validateReleaseClass(manifest.Version, false, manifest.Prerelease, expectedChannel); err != nil {
		return selectedRelease{}, err
	}
	checksums, err := readReleaseMetadata(filepath.Join(absolute, releaseChecksumsName), "local SHA256SUMS")
	if err != nil {
		return selectedRelease{}, err
	}
	assetName := targetArtifact(manifest.Version)
	var selected ReleaseAsset
	count := 0
	for _, asset := range manifest.Assets {
		if asset.Name == assetName {
			selected = asset
			count++
		}
	}
	if count != 1 {
		return selectedRelease{}, fmt.Errorf("local release manifest must contain exactly one %s", assetName)
	}
	digest, err := checksumForAsset(checksums, assetName)
	if err != nil {
		return selectedRelease{}, err
	}
	if digest != selected.SHA256 {
		return selectedRelease{}, errors.New("release manifest and SHA256SUMS disagree")
	}
	if err := validateChecksumInventory(manifest, manifestBody, checksums); err != nil {
		return selectedRelease{}, err
	}
	if err := validateLocalInventory(absolute, manifest, checksums); err != nil {
		return selectedRelease{}, err
	}
	if err := verifyReleaseSignature(manifest, func(name string) ([]byte, error) {
		return boundedio.ReadRegularFile(filepath.Join(absolute, name), releaseauth.MaxSignatureBytes)
	}); err != nil {
		return selectedRelease{}, err
	}
	return selectedRelease{manifest: manifest, asset: selected, localDir: absolute, channel: expectedChannel}, nil
}

func loadReleaseManifest(path string) (ReleaseManifest, []byte, error) {
	body, err := readReleaseMetadata(path, "release manifest")
	if err != nil {
		return ReleaseManifest{}, nil, err
	}
	manifest, err := decodeReleaseManifest(body)
	if err != nil {
		return ReleaseManifest{}, nil, err
	}
	return manifest, body, nil
}

func readReleaseMetadata(path, label string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", label, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a real regular file", label)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", label, err)
	}
	body, readErr := io.ReadAll(io.LimitReader(file, maxReleaseMetadataBytes+1))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return nil, fmt.Errorf("read %s: %w", label, errors.Join(readErr, closeErr))
	}
	if len(body) > maxReleaseMetadataBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", label, maxReleaseMetadataBytes)
	}
	return body, nil
}

func decodeReleaseManifest(body []byte) (ReleaseManifest, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var manifest ReleaseManifest
	if err := decoder.Decode(&manifest); err != nil {
		return ReleaseManifest{}, fmt.Errorf("decode release manifest: %w", err)
	}
	if err := requireJSONEOF(decoder); err != nil {
		return ReleaseManifest{}, fmt.Errorf("decode release manifest: %w", err)
	}
	if err := ValidateReleaseManifest(manifest); err != nil {
		return ReleaseManifest{}, err
	}
	return manifest, nil
}

func validateOnlineInventory(release githubRelease, manifest ReleaseManifest) error {
	expected := map[string]int64{
		releaseManifestName:  -1,
		releaseChecksumsName: -1,
	}
	for _, asset := range manifest.Assets {
		expected[asset.Name] = asset.Size
	}
	if len(release.Assets) != len(expected) {
		return errors.New("GitHub release inventory does not match the strict release manifest")
	}
	for _, asset := range release.Assets {
		expectedSize, ok := expected[asset.Name]
		if !ok {
			return fmt.Errorf("GitHub release contains unmanifested asset %q", asset.Name)
		}
		if expectedSize >= 0 && asset.Size != expectedSize {
			return fmt.Errorf("GitHub release asset size disagrees with manifest: %s", asset.Name)
		}
	}
	return nil
}

// ReleaseSignatureName names the asset that signs a release. It is an ordinary
// asset of the manifest, because a version of Reconc without signatures refuses
// a release with a file that the manifest does not list.
func ReleaseSignatureName(version string) string {
	return "reconc-" + version + ".sig"
}

// SignedReleaseText is what a release signature covers: the tag and the digest
// of every asset but the signature itself.
func SignedReleaseText(manifest ReleaseManifest) []byte {
	var text strings.Builder
	text.WriteString("reconc release signature v1\n" + manifest.Tag + "\n")
	for _, asset := range manifest.Assets {
		if asset.Name != ReleaseSignatureName(manifest.Version) {
			text.WriteString(asset.SHA256 + "  " + asset.Name + "\n")
		}
	}
	return []byte(text.String())
}

func verifyReleaseSignature(manifest ReleaseManifest, read func(name string) ([]byte, error)) error {
	name := ReleaseSignatureName(manifest.Version)
	asset, signed := releaseAssetByName(manifest, name)
	if !signed {
		return fmt.Errorf("%s carries no signature; use the install script to install version %s", manifest.Tag, manifest.Version)
	}
	signature, err := read(name)
	if err != nil {
		return fmt.Errorf("read the release signature: %w", err)
	}
	if digest := sha256.Sum256(signature); hex.EncodeToString(digest[:]) != asset.SHA256 {
		return errors.New("the release signature does not match its checksum")
	}
	return releaseauth.Verify(releasePublicKey, SignedReleaseText(manifest), signature)
}

func releaseAssetByName(manifest ReleaseManifest, name string) (ReleaseAsset, bool) {
	for _, asset := range manifest.Assets {
		if asset.Name == name {
			return asset, true
		}
	}
	return ReleaseAsset{}, false
}

// ValidateReleaseManifest enforces the release inventory accepted by update
// consumers and release producers.
func ValidateReleaseManifest(manifest ReleaseManifest) error {
	if manifest.FormatVersion != releaseManifestFormat || manifest.Repository != releaseRepository {
		return errors.New("unsupported release manifest identity")
	}
	version, err := versionFromTag(manifest.Tag)
	if err != nil || version != manifest.Version {
		return errors.New("release manifest tag and version disagree")
	}
	if len(manifest.Assets) == 0 || len(manifest.Assets) > maxReleaseAssets {
		return fmt.Errorf("release manifest must contain 1 to %d assets", maxReleaseAssets)
	}
	seen := map[string]bool{}
	previousName := ""
	for _, asset := range manifest.Assets {
		if filepath.Base(asset.Name) != asset.Name || !artifactNamePattern().MatchString(asset.Name) ||
			!sha256Pattern().MatchString(asset.SHA256) || asset.Size <= 0 {
			return fmt.Errorf("invalid release asset %q", asset.Name)
		}
		if seen[asset.Name] {
			return fmt.Errorf("duplicate release asset %q", asset.Name)
		}
		if previousName != "" && asset.Name <= previousName {
			return errors.New("release assets must be sorted by name")
		}
		seen[asset.Name] = true
		previousName = asset.Name
	}
	return nil
}

func validateLocalInventory(directory string, manifest ReleaseManifest, checksums []byte) error {
	expected := map[string]bool{releaseManifestName: true, releaseChecksumsName: true}
	for _, asset := range manifest.Assets {
		expected[asset.Name] = true
		path := filepath.Join(directory, asset.Name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("local release asset is missing or irregular: %s", asset.Name)
		}
		if info.Size() != asset.Size {
			return fmt.Errorf("local release asset size mismatch: %s", asset.Name)
		}
		checksum, err := checksumForAsset(checksums, asset.Name)
		if err != nil || checksum != asset.SHA256 {
			return fmt.Errorf("local checksum identity failed for %s", asset.Name)
		}
		actual, err := fileSHA256(path)
		if err != nil || actual != asset.SHA256 {
			return fmt.Errorf("local release asset checksum mismatch: %s", asset.Name)
		}
	}
	entries, err := boundedio.ReadDirNoSymlink(directory, maxReleaseDirEntries)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return fmt.Errorf("local release entry must be a real regular file: %s", entry.Name())
		}
		if !expected[entry.Name()] {
			return fmt.Errorf("unexpected local release entry %q", entry.Name())
		}
	}
	return nil
}

func validateChecksumInventory(manifest ReleaseManifest, manifestBody, checksums []byte) error {
	expected := make(map[string]string, len(manifest.Assets)+1)
	for _, asset := range manifest.Assets {
		expected[asset.Name] = asset.SHA256
	}
	manifestDigest := sha256.Sum256(manifestBody)
	expected[releaseManifestName] = hex.EncodeToString(manifestDigest[:])
	actual, err := parseChecksumManifest(checksums)
	if err != nil {
		return err
	}
	if len(actual) != len(expected) {
		return errors.New("SHA256SUMS inventory does not match the strict release manifest")
	}
	for name, digest := range expected {
		if actual[name] != digest {
			return fmt.Errorf("SHA256SUMS disagrees with release manifest for %s", name)
		}
	}
	return nil
}

func parseChecksumManifest(body []byte) (map[string]string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 64<<10), maxReleaseMetadataBytes)
	out := map[string]string{}
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 {
			return nil, errors.New("malformed SHA256SUMS entry")
		}
		digest := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if filepath.Base(name) != name || !artifactNamePattern().MatchString(name) ||
			!sha256Pattern().MatchString(digest) {
			return nil, fmt.Errorf("invalid SHA256SUMS entry for %q", name)
		}
		if _, exists := out[name]; exists {
			return nil, fmt.Errorf("duplicate SHA256SUMS entry for %s", name)
		}
		out[name] = digest
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// materializeCandidate streams the selected release binary into destination
// and returns the embedded provenance it verified.
func materializeCandidate(ctx context.Context, release selectedRelease, destination string, observe updateObserver) (buildprovenance.Provenance, error) {
	before, err := os.Lstat(destination)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() || before.Size() != 0 {
		return buildprovenance.Provenance{}, fmt.Errorf("update candidate must be a new empty regular file: %s", destination)
	}
	file, err := os.OpenFile(destination, os.O_WRONLY, 0)
	if err != nil {
		return buildprovenance.Provenance{}, fmt.Errorf("open update candidate: %w", err)
	}
	opened, statErr := file.Stat()
	afterOpen, pathErr := os.Lstat(destination)
	if statErr != nil || pathErr != nil || !os.SameFile(before, opened) || !os.SameFile(opened, afterOpen) {
		return buildprovenance.Provenance{}, errors.Join(errors.New("update candidate changed identity while opening"), statErr, pathErr, file.Close())
	}
	closed := false
	closeWith := func(primary error) error {
		if closed {
			return primary
		}
		closed = true
		return errors.Join(primary, file.Close())
	}
	if err := file.Chmod(0o700); err != nil {
		return buildprovenance.Provenance{}, closeWith(fmt.Errorf("make release candidate executable: %w", err))
	}
	write := func(source io.Reader) error {
		return copyReleaseCandidate(ctx, file, observe.progressReader(UpdatePhaseDownload, source, release.asset.Size), release.asset)
	}
	if release.localDir != "" {
		source := filepath.Join(release.localDir, release.asset.Name)
		err = boundedio.WithRegularFileSnapshot(source, maxBinaryBytes, func(sourceFile *os.File, _ os.FileInfo) error {
			return write(sourceFile)
		})
	} else {
		err = streamDownload(ctx, release.asset.URL, write)
	}
	if err != nil {
		return buildprovenance.Provenance{}, closeWith(err)
	}
	if err := file.Sync(); err != nil {
		return buildprovenance.Provenance{}, closeWith(fmt.Errorf("sync release candidate: %w", err))
	}
	if err := file.Close(); err != nil {
		closed = true
		return buildprovenance.Provenance{}, fmt.Errorf("close release candidate: %w", err)
	}
	closed = true
	after, err := os.Lstat(destination)
	modeMatches, modeErr := releaseCandidateModeMatches(destination, after, 0o700)
	if err != nil || modeErr != nil || !os.SameFile(before, after) || after.Size() != release.asset.Size || !modeMatches {
		return buildprovenance.Provenance{}, errors.Join(errors.New("release candidate changed identity, size, or mode after streaming"), err, modeErr)
	}
	provenance, err := buildprovenance.InspectBinary(destination)
	if err != nil {
		return buildprovenance.Provenance{}, err
	}
	if provenance.Version != release.manifest.Version ||
		provenance.GOOS != runtime.GOOS || provenance.GOARCH != runtime.GOARCH {
		return buildprovenance.Provenance{}, errors.New("release candidate embedded identity does not match target")
	}
	return provenance, nil
}

func copyReleaseCandidate(ctx context.Context, destination io.Writer, source io.Reader, asset ReleaseAsset) error {
	if asset.Size <= 0 || asset.Size > maxBinaryBytes {
		return fmt.Errorf("release candidate size %d is outside the supported range", asset.Size)
	}
	hash := sha256.New()
	written, err := io.CopyBuffer(
		io.MultiWriter(destination, hash),
		io.LimitReader(&contextReader{ctx: ctx, reader: source}, maxBinaryBytes+1),
		make([]byte, binaryCopyBufferBytes),
	)
	if err != nil {
		return fmt.Errorf("stream release candidate: %w", err)
	}
	if written != asset.Size {
		return fmt.Errorf("release candidate size mismatch: got %d, want %d", written, asset.Size)
	}
	if digest := hex.EncodeToString(hash.Sum(nil)); digest != asset.SHA256 {
		return errors.New("release candidate checksum mismatch")
	}
	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *contextReader) Read(buffer []byte) (int, error) {
	select {
	case <-reader.ctx.Done():
		return 0, reader.ctx.Err()
	default:
		return reader.reader.Read(buffer)
	}
}

func streamDownload(parent context.Context, endpoint string, use func(io.Reader) error) (resultErr error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" {
		return fmt.Errorf("release URL must be valid HTTPS: %q", endpoint)
	}
	// The idle timer covers the wait for response headers and every gap
	// between body reads; progress resets it.
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	idle := time.AfterFunc(releaseDownloadIdleTimeout, cancel)
	defer idle.Stop()
	defer func() {
		if resultErr != nil && parent.Err() == nil && ctx.Err() != nil {
			resultErr = fmt.Errorf("release download stalled: no data for %s: %w", releaseDownloadIdleTimeout, resultErr)
		}
	}()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/octet-stream")
	request.Header.Set("User-Agent", "reconc-update")
	response, err := lifecycleHTTPClient.Do(request)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, response.Body.Close()) }()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return fmt.Errorf("release endpoint returned HTTP %d", response.StatusCode)
	}
	idle.Reset(releaseDownloadIdleTimeout)
	return use(&idleResetReader{reader: response.Body, timer: idle})
}

// idleResetReader restarts the download's idle timer whenever bytes arrive.
type idleResetReader struct {
	reader io.Reader
	timer  *time.Timer
}

func (reader *idleResetReader) Read(buffer []byte) (int, error) {
	count, err := reader.reader.Read(buffer)
	if count > 0 {
		reader.timer.Reset(releaseDownloadIdleTimeout)
	}
	return count, err
}

func checksumForAsset(manifest []byte, assetName string) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(manifest))
	scanner.Buffer(make([]byte, 64<<10), maxReleaseMetadataBytes)
	digest := ""
	matches := 0
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 {
			return "", errors.New("malformed SHA256SUMS entry")
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name != assetName {
			continue
		}
		if !sha256Pattern().MatchString(strings.ToLower(fields[0])) {
			return "", fmt.Errorf("invalid checksum for %s", assetName)
		}
		digest = strings.ToLower(fields[0])
		matches++
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if matches != 1 {
		return "", fmt.Errorf("SHA256SUMS must contain exactly one %s entry", assetName)
	}
	return digest, nil
}

func validateReleaseClass(version string, draft bool, prerelease bool, channel Channel) error {
	parsed, err := parseSemanticVersion(version)
	if err != nil {
		return err
	}
	if draft {
		return errors.New("draft releases cannot be selected")
	}
	actualPrerelease := len(parsed.Prerelease) > 0
	if actualPrerelease != prerelease {
		return errors.New("release prerelease flag and semantic version disagree")
	}
	if channel == ChannelStable && actualPrerelease {
		return errors.New("stable channel cannot select a prerelease")
	}
	return nil
}

func versionFromTag(tag string) (string, error) {
	if !strings.HasPrefix(tag, "reconc-v") {
		return "", fmt.Errorf("unexpected release tag %q", tag)
	}
	version := strings.TrimPrefix(tag, "reconc-v")
	if _, err := parseSemanticVersion(version); err != nil {
		return "", err
	}
	return version, nil
}

func parseSemanticVersion(value string) (semanticVersion, error) {
	parsed, err := semver.Parse(value)
	if err != nil {
		return semanticVersion{}, err
	}
	if len(parsed.Build) != 0 {
		return semanticVersion{}, fmt.Errorf("version %q is not supported semantic versioning", value)
	}
	return parsed, nil
}

func compareSemanticVersions(left semanticVersion, right semanticVersion) int {
	return semver.Compare(left, right)
}
