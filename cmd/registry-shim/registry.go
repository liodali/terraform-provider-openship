package main

// The OpenTofu provider registry protocol (providers.v1), served from Gitea
// releases. Endpoint reference: opentofu.org/docs/internals/provider-registry-protocol

import (
	"context"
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
	Forge       string // "github" | "gitea"
	APIBase     string // full API root (https://api.github.com or instance /api/v1)
	Token       string // optional; public repos need none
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

// giteaRelease mirrors the subset of the forge release API the shim consumes.
// Gitea implements the GitHub release API shape, so one struct serves both.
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

// releasesEndpoint returns the releases listing URL for the configured forge.
func (c shimConfig) releasesEndpoint() string {
	switch c.Forge {
	case "gitea":
		return fmt.Sprintf("%s/repos/%s/%s/releases?limit=50",
			strings.TrimRight(c.APIBase, "/"), url.PathEscape(c.Owner), url.PathEscape(c.Repo))
	default: // github
		return fmt.Sprintf("%s/repos/%s/%s/releases?per_page=50",
			strings.TrimRight(c.APIBase, "/"), url.PathEscape(c.Owner), url.PathEscape(c.Repo))
	}
}

// authHeader formats the forge's credential header. GitHub uses Bearer;
// Gitea uses its "token" scheme. Empty when no token is configured (public
// repositories need none).
func (c shimConfig) authHeader() string {
	if c.Token == "" {
		return ""
	}
	if c.Forge == "gitea" {
		return "token " + c.Token
	}
	return "Bearer " + c.Token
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
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.config.releasesEndpoint(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	if header := s.config.authHeader(); header != "" {
		request.Header.Set("Authorization", header)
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
				"shasum": s.sumsDigest(request.Context(), &entry, &platform),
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
	if header := s.config.authHeader(); header != "" {
		proxyRequest.Header.Set("Authorization", header)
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

// sumsDigest returns the zip's SHA256 hex digest as declared in the SIGNED
// SHA256SUMS document — the source of truth by definition (it must agree
// with what OpenTofu's archive authentication computes). Parsing the signed
// document avoids a second asset fetch and cannot drift from it. The result
// is cached per version tag + asset name.
func (s *shim) sumsDigest(ctx context.Context, entry *versionEntry, platform *platformAsset) string {
	if platform.Zip == nil || entry.SHASums == nil {
		return ""
	}
	s.shaMu.Lock()
	defer s.shaMu.Unlock()
	key := entry.Tag + "/" + platform.Zip.Name
	if cached, ok := s.shaCache[key]; ok {
		return cached
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, entry.SHASums.BrowserDownloadURL, nil)
	if err != nil {
		return ""
	}
	if header := s.config.authHeader(); header != "" {
		request.Header.Set("Authorization", header)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return ""
	}
	document, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return ""
	}
	digest := ""
	for _, line := range strings.Split(string(document), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 2 && fields[1] == platform.Zip.Name {
			digest = fields[0]
			break
		}
	}
	s.shaCache[key] = digest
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
