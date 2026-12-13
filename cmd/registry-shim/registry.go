package main

// The OpenTofu provider registry protocol (providers.v1), served from Gitea
// releases. Endpoint reference: opentofu.org/docs/internals/provider-registry-protocol

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type shimConfig struct {
	GiteaURL    string
	GiteaToken  string
	Owner       string
	Repo        string
	Namespace   string
	BinaryName  string
	ExternalURL string
	// GPGArmor is the armored public key releases are signed with; served in
	// gpg_public_keys so OpenTofu can verify SHA256SUMS signatures.
	GPGArmor string
	GPGKeyID string
}

// shim implements the three protocol endpoints plus streaming asset proxies.
type shim struct {
	config shimConfig
	client *http.Client

	mu        sync.Mutex
	cache     *releaseIndex
	cacheTime time.Time

	shaMu    sync.Mutex
	shaCache map[string]string // asset name → sha256 hex
}

func newShim(config shimConfig) *shim {
	return &shim{config: config, client: &http.Client{Timeout: 60 * time.Second}, shaCache: map[string]string{}}
}

// giteaRelease mirrors the subset of the GitHub-compatible Gitea release API
// the shim consumes.
type giteaRelease struct {
	TagName    string       `json:"tag_name"`
	Prerelease bool         `json:"prerelease"`
	Draft      bool         `json:"draft"`
	Assets     []giteaAsset `json:"assets"`
}

type giteaAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// platformAsset is one downloadable platform build within a release version.
type platformAsset struct {
	OS   string
	Arch string
	Zip  *giteaAsset
}

// versionEntry is one release version. The SHA256SUMS (and its signature)
// are per VERSION across all platforms, per the publishing conventions.
type versionEntry struct {
	Version   string // no "v" prefix
	Tag       string
	Protocols []string
	Platforms []platformAsset
	SHASums   *giteaAsset
	SHASig    *giteaAsset
}

// releaseIndex is a parsed, semver-desc view of one provider's releases,
// plus a name→asset lookup for the streaming routes.
type releaseIndex struct {
	Versions []versionEntry
	Assets   map[string]giteaAsset
}

var assetPattern = regexp.MustCompile(
	`^(?P<base>.+)_(?P<version>\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?)_(?P<os>[a-z]+)_(?P<arch>[a-z0-9]+)\.zip$`)

// Capture-group indices, resolved once (FindStringSubmatch is positional).
var (
	idxBase    = assetPattern.SubexpIndex("base")
	idxVersion = assetPattern.SubexpIndex("version")
	idxOS      = assetPattern.SubexpIndex("os")
	idxArch    = assetPattern.SubexpIndex("arch")
)

var versionOnlyPattern = regexp.MustCompile(`^v(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?)$`)

func (s *shim) giteaReleases(ctx context.Context) ([]giteaRelease, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/api/v1/repos/%s/%s/releases?limit=50", s.config.GiteaURL,
			url.PathEscape(s.config.Owner), url.PathEscape(s.config.Repo)), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	if s.config.GiteaToken != "" {
		request.Header.Set("Authorization", "token "+s.config.GiteaToken)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gitea releases: status %d: %.400s", response.StatusCode, body)
	}
	var releases []giteaRelease
	if err := json.Unmarshal(body, &releases); err != nil {
		return nil, fmt.Errorf("gitea releases: decode: %w", err)
	}
	return releases, nil
}

// index returns the parsed release index, cached briefly so `tofu init`
// storms don't hammer Gitea.
func (s *shim) index(ctx context.Context) (*releaseIndex, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache != nil && time.Since(s.cacheTime) < 30*time.Second {
		return s.cache, nil
	}

	releases, err := s.giteaReleases(ctx)
	if err != nil {
		return nil, err
	}

	index := &releaseIndex{Assets: map[string]giteaAsset{}}
	for _, release := range releases {
		if release.Draft || release.Prerelease {
			continue
		}
		match := versionOnlyPattern.FindStringSubmatch(release.TagName)
		if match == nil {
			continue // not a provider release tag
		}
		entry := versionEntry{
			Version:   match[1],
			Tag:       release.TagName,
			Protocols: []string{"6.0"},
		}
		for i := range release.Assets {
			asset := release.Assets[i]
			index.Assets[asset.Name] = asset

			if asset.Name == fmt.Sprintf("%s_%s_SHA256SUMS", s.config.BinaryName, entry.Version) {
				assetCopy := asset
				entry.SHASums = &assetCopy
				continue
			}
			if asset.Name == fmt.Sprintf("%s_%s_SHA256SUMS.sig", s.config.BinaryName, entry.Version) {
				assetCopy := asset
				entry.SHASig = &assetCopy
				continue
			}
			if parts := assetPattern.FindStringSubmatch(asset.Name); parts != nil &&
				parts[idxBase] == s.config.BinaryName && parts[idxVersion] == entry.Version {
				assetCopy := asset
				entry.Platforms = append(entry.Platforms, platformAsset{
					OS:   parts[idxOS],
					Arch: parts[idxArch],
					Zip:  &assetCopy,
				})
			}
		}
		if len(entry.Platforms) > 0 && entry.SHASums != nil {
			index.Versions = append(index.Versions, entry)
		}
	}
	sort.Slice(index.Versions, func(i, j int) bool {
		return compareSemver(index.Versions[i].Version, index.Versions[j].Version) > 0
	})

	s.cache = index
	s.cacheTime = time.Now()
	return index, nil
}

// compareSemver orders dotted versions numerically; ties keep insertion order
// (suffixes like -beta sort by string, which is fine for release filtering).
func compareSemver(a, b string) int {
	aParts := strings.Split(a, "-")[0]
	bParts := strings.Split(b, "-")[0]
	aNums := strings.Split(aParts, ".")
	bNums := strings.Split(bParts, ".")
	for i := 0; i < 3; i++ {
		aValue, bValue := 0, 0
		if i < len(aNums) {
			aValue, _ = strconv.Atoi(aNums[i])
		}
		if i < len(bNums) {
			bValue, _ = strconv.Atoi(bNums[i])
		}
		if aValue != bValue {
			return aValue - bValue
		}
	}
	return strings.Compare(a, b)
}

func (s *shim) serviceDiscovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		// The provider registry protocol uses RELATIVE discovery URLs per the
		// OpenTofu docs, so the shim works behind any reverse-proxy prefix.
		"providers.v1": "/v1/providers/",
	})
}

// routes wires the providers.v1 protocol surface; shared by main and tests.
func (s *shim) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/terraform.json", s.serviceDiscovery)
	mux.HandleFunc("GET /v1/providers/{namespace}/{type}/versions", s.versions)
	mux.HandleFunc("GET /v1/providers/{namespace}/{type}/{version}/download/{os}/{arch}", s.download)
	mux.HandleFunc("GET /v1/providers/{namespace}/{type}/{version}/asset/{os}/{arch}", s.asset)
	mux.HandleFunc("GET /asset-file/{name}", s.assetFile)
	return mux
}

// versions handles GET /v1/providers/{namespace}/{type}/versions.
func (s *shim) versions(w http.ResponseWriter, request *http.Request) {
	if !s.authorizedNamespace(request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	index, err := s.index(request.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	type platform struct {
		OS   string `json:"os"`
		Arch string `json:"arch"`
	}
	type version struct {
		Version   string     `json:"version"`
		Protocols []string   `json:"protocols"`
		Platforms []platform `json:"platforms"`
	}
	payload := struct {
		Versions []version `json:"versions"`
	}{Versions: []version{}}
	for _, entry := range index.Versions {
		v := version{Version: entry.Version, Protocols: entry.Protocols, Platforms: []platform{}}
		for _, p := range entry.Platforms {
			v.Platforms = append(v.Platforms, platform{OS: p.OS, Arch: p.Arch})
		}
		payload.Versions = append(payload.Versions, v)
	}
	writeJSON(w, http.StatusOK, payload)
}

// download handles GET .../download/{os}/{arch} — metadata only. The
// download_url points back at the shim's streaming asset endpoint so private
// Gitea repositories work without exposing credentials to the CLI.
func (s *shim) download(w http.ResponseWriter, request *http.Request) {
	if !s.authorizedNamespace(request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	index, err := s.index(request.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	version := request.PathValue("version")
	osName := request.PathValue("os")
	arch := request.PathValue("arch")

	for _, entry := range index.Versions {
		if entry.Version != version {
			continue
		}
		for _, platform := range entry.Platforms {
			if platform.OS != osName || platform.Arch != arch || platform.Zip == nil {
				continue
			}
			payload := map[string]any{
				"protocols": entry.Protocols,
				"os":        osName,
				"arch":      arch,
				"filename":  platform.Zip.Name,
				"download_url": fmt.Sprintf("/v1/providers/%s/%s/%s/asset/%s/%s",
					s.config.Namespace, binaryType(s.config.BinaryName), version, osName, arch),
				"shasums_url": fmt.Sprintf("/asset-file/%s", url.PathEscape(entry.SHASums.Name)),
				// OpenTofu's registry client requires the SHA256 digest of the
				// zip itself in the metadata (a protocol extension beyond the
				// Terraform original).
				"shasum": s.assetSHA256(request.Context(), platform.Zip),
				// Terraform-protocol legacy location…
				"gpg_public_keys": s.gpgPublicKeys(),
				// …but OpenTofu's client reads the keys from signing_keys, and
				// ENFORCES signature validation for any non-default registry
				// hostname. Serve both shapes.
				"signing_keys": map[string]any{"gpg_public_keys": s.gpgPublicKeys()},
			}
			if entry.SHASig != nil {
				payload["shasums_signature_url"] = "/asset-file/" + url.PathEscape(entry.SHASig.Name)
			}
			writeJSON(w, http.StatusOK, payload)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "version/platform not found"})
}

// asset streams the provider binary through the shim so private repositories
// work: the CLI never sees Gitea credentials.
func (s *shim) asset(w http.ResponseWriter, request *http.Request) {
	if !s.authorizedNamespace(request) {
		http.NotFound(w, request)
		return
	}
	index, err := s.index(request.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	version := request.PathValue("version")
	osName := request.PathValue("os")
	arch := request.PathValue("arch")

	for _, entry := range index.Versions {
		if entry.Version != version {
			continue
		}
		for _, platform := range entry.Platforms {
			if platform.OS == osName && platform.Arch == arch && platform.Zip != nil {
				s.stream(w, request, platform.Zip)
				return
			}
		}
	}
	http.NotFound(w, request)
}

// stream proxies one Gitea asset to the client.
func (s *shim) stream(w http.ResponseWriter, request *http.Request, asset *giteaAsset) {
	proxyRequest, err := http.NewRequestWithContext(request.Context(), http.MethodGet, asset.BrowserDownloadURL, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if s.config.GiteaToken != "" {
		proxyRequest.Header.Set("Authorization", "token "+s.config.GiteaToken)
	}
	response, err := s.client.Do(proxyRequest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		http.Error(w, fmt.Sprintf("gitea asset: status %d", response.StatusCode), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+asset.Name+`"`)
	if response.ContentLength > 0 {
		w.Header().Set("Content-Length", fmt.Sprint(response.ContentLength))
	}
	_, _ = io.Copy(w, response.Body)
}

// assetFile streams any release asset by exact name (SHA256SUMS, signature).
func (s *shim) assetFile(w http.ResponseWriter, request *http.Request) {
	name, err := url.PathUnescape(request.PathValue("name"))
	if err != nil {
		http.NotFound(w, request)
		return
	}
	index, err := s.index(request.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	asset, ok := index.Assets[name]
	if !ok {
		http.NotFound(w, request)
		return
	}
	s.stream(w, request, &asset)
}

// gpgPublicKeys renders the signing-key list for download responses. With no
// configured key, OpenTofu still installs (checksums verified) but reports
// the release as unsigned.
func (s *shim) gpgPublicKeys() []map[string]string {
	if s.config.GPGArmor == "" {
		return []map[string]string{}
	}
	return []map[string]string{{
		"key_id":      s.config.GPGKeyID,
		"ascii_armor": s.config.GPGArmor,
	}}
}

// assetSHA256 computes (once, then caches) the SHA256 hex digest of a Gitea
// asset by streaming it through the shim's own authenticated client.
func (s *shim) assetSHA256(ctx context.Context, asset *giteaAsset) string {
	s.shaMu.Lock()
	defer s.shaMu.Unlock()
	if cached, ok := s.shaCache[asset.Name]; ok {
		return cached
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.BrowserDownloadURL, nil)
	if err != nil {
		return ""
	}
	if s.config.GiteaToken != "" {
		request.Header.Set("Authorization", "token "+s.config.GiteaToken)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, response.Body); err != nil {
		return ""
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	s.shaCache[asset.Name] = digest
	return digest
}

// binaryType derives the provider `type` from the binary name:
// terraform-provider-openship → openship.
func binaryType(binaryName string) string {
	return strings.TrimPrefix(path.Base(binaryName), "terraform-provider-")
}

// authorizedNamespace keeps the surface single-tenant: this shim serves
// exactly one namespace.
func (s *shim) authorizedNamespace(request *http.Request) bool {
	return request.PathValue("namespace") == s.config.Namespace
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
