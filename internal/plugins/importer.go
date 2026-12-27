package plugins

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// ImportFormat represents supported plugin archive formats
type ImportFormat string

const (
	ImportFormatZip   ImportFormat = "zip"
	ImportFormatTarGz ImportFormat = "tar.gz"
)

// ImportRequest contains details for manual plugin import
type ImportRequest struct {
	FilePath      string       // Path to the plugin archive file
	Format        ImportFormat // Archive format (zip or tar.gz)
	MaxSizeBytes  int64        // Maximum allowed archive size
	TrustLevel    string       // Trust level to assign (untrusted or verified; "trusted" is marketplace-only, ut-docs#7056)
	Uploader      string       // User/actor performing the import
	SkipSignature bool         // Skip signature verification; honoured only in a -tags devplugins build (ADR-0158)
}

// ImportResult contains the outcome of an import operation
type ImportResult struct {
	PluginID      string
	Version       string
	Name          string
	ExtractedPath string
	Manifest      *Manifest
	Warnings      []string
}

// maxExtractedPluginBytes caps how much a plugin archive may expand to on
// disk. The archive FILE is size-checked before extraction, but compressed
// data can expand orders of magnitude (a decompression bomb) — without a cap
// on the extracted output a 200MB upload could fill the till's disk before
// checkDiskBudget (which runs after extraction) ever sees it. 1GB matches the
// documented per-plugin storage budget in checkDiskBudget.
const maxExtractedPluginBytes = int64(1024 * 1024 * 1024)

// Importer handles manual plugin imports from local files
type Importer struct {
	db             *sql.DB
	pluginBaseDir  string
	verifier       *ManifestVerifier
	manifestParser func(io.Reader) (*Manifest, error)
	// maxExtractedBytes bounds total decompressed output per import
	// (maxExtractedPluginBytes unless a test lowers it).
	maxExtractedBytes int64
	// renameDir moves the extracted tree into place (os.Rename; a test
	// swaps it to check what is still open at that moment, ut-docs#8605).
	renameDir func(oldpath, newpath string) error
}

// NewImporter creates a new plugin importer
func NewImporter(db *sql.DB, pluginBaseDir string, verifier *ManifestVerifier) *Importer {
	return &Importer{
		db:                db,
		pluginBaseDir:     pluginBaseDir,
		verifier:          verifier,
		manifestParser:    ParseManifest,
		maxExtractedBytes: maxExtractedPluginBytes,
		renameDir:         os.Rename,
	}
}

// Import performs manual plugin import from a local file (T027)
func (imp *Importer) Import(ctx context.Context, req *ImportRequest) (*ImportResult, error) {
	log := logging.L()

	// Validate request
	if req.FilePath == "" {
		return nil, fmt.Errorf("file path is required")
	}
	// ADR-0158: without a verifier nothing can be checked, so nothing is
	// imported — and SkipSignature means nothing — unless this is a
	// -tags devplugins build.
	skipSignature := req.SkipSignature && allowUnsignedPlugins
	if imp.verifier == nil && !allowUnsignedPlugins {
		return nil, fmt.Errorf("plugin import refused: %w", ErrNoMarketplaceKey)
	}

	if req.MaxSizeBytes <= 0 {
		req.MaxSizeBytes = 200 * 1024 * 1024 // Default 200 MB
	}

	// Check file exists and size
	fileInfo, err := os.Stat(req.FilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to stat file: %w", err)
	}

	if fileInfo.Size() > req.MaxSizeBytes {
		return nil, fmt.Errorf("file size %d exceeds maximum %d bytes", fileInfo.Size(), req.MaxSizeBytes)
	}

	// Detect format if not specified
	if req.Format == "" {
		req.Format = detectFormat(req.FilePath)
	}

	// Create temporary extraction directory. MkdirTemp (not a fixed
	// pid-derived name): two imports in the same process would otherwise
	// share one directory and extract over / delete each other.
	if err := os.MkdirAll(filepath.Join(imp.pluginBaseDir, "tmp"), 0755); err != nil {
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}
	tempDir, err := os.MkdirTemp(filepath.Join(imp.pluginBaseDir, "tmp"), "import-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer os.RemoveAll(tempDir)

	// Extract archive
	log.Infof("[Importer] Extracting %s archive: %s", req.Format, req.FilePath)
	if err := imp.extractArchive(req.FilePath, tempDir, req.Format); err != nil {
		return nil, fmt.Errorf("failed to extract archive: %w", err)
	}

	// Parse and validate manifest
	manifestPath := filepath.Join(tempDir, "manifest.json")
	manifestFile, err := os.Open(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("manifest.json not found in archive: %w", err)
	}
	manifest, err := imp.manifestParser(manifestFile)
	// Close now, not at return: Windows cannot rename the extracted folder
	// below while a file inside it is open (ut-docs#8605).
	_ = manifestFile.Close()
	if err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}
	// ADR-0169: a cloud-hosted plugin never installs on a till.
	if err := manifest.RefuseOnTill(); err != nil {
		return nil, err
	}
	// App Store channel (ADR-0194, Apple 2.5.2): no imported code plugin.
	// Refused here, before the live dir is touched.
	if err := RefuseCodeRuntime(manifest.Runtime); err != nil {
		return nil, err
	}
	// Verify manifest (signature check skippable only in a devplugins build). The
	// manifest was already parsed above; VerifyManifest re-reads the file
	// itself, so there is nothing to reopen (the old reopen leaked the new
	// handle — the deferred Close was bound to the original one).
	if !skipSignature && imp.verifier != nil {
		if _, err := imp.verifier.VerifyManifest(manifestPath); err != nil {
			return nil, fmt.Errorf("manifest verification failed: %w", err)
		}
	}
	// After the signature: an unsigned file is refused as such, never as
	// "needs a newer till".
	if err := refuseOnOlderTill(manifest, buildinfo.Version); err != nil {
		return nil, err
	}
	if err := refuseMissingFunctions(manifest, tempDir); err != nil {
		return nil, err
	}

	result := &ImportResult{
		PluginID: manifest.ID,
		Version:  manifest.Version,
		Name:     manifest.Name,
		Manifest: manifest,
		Warnings: []string{},
	}

	if skipSignature {
		result.Warnings = append(result.Warnings, "Signature verification skipped (devplugins build)")
	}

	// id and version become directory names below; refuse anything that is
	// not a single safe path segment, whichever parser produced them
	// (ut-docs#2891).
	if err := validatePluginID(manifest.ID); err != nil {
		return nil, err
	}
	if err := validatePluginVersion(manifest.Version); err != nil {
		return nil, err
	}

	// Held until return, like Rollback: the live dir replace below and its
	// PersistManifest must not interleave with a Rollback, StoreVersion or
	// uninstall of the same plugin (ut-docs#3273). No caller holds it here.
	defer lockPluginTree(imp.pluginBaseDir, manifest.ID)()

	// Check disk budget (prevent excessive plugin storage)
	if err := imp.checkDiskBudget(manifest.ID, manifest.Version, tempDir); err != nil {
		return nil, fmt.Errorf("disk budget check failed: %w", err)
	}

	// Refuse a revoked release before the live dir is touched, so a refused
	// re-import of an installed version keeps its files (ut-docs#5658).
	// PersistManifest re-checks as the backstop.
	if err := CheckNotRevoked(ctx, data.NewPluginRepo(imp.db), nil, manifest.ID, manifest.Version); err != nil {
		return nil, err
	}

	// Own-database migrations (ADR-0121 4): the SQL must be covered by the
	// signed manifest, i.e. the archive hash equals manifest.artifact_hash.
	// Only an explicit devplugins unsigned import skips that.
	covered := skipSignature
	if manifest.DB != nil && !covered {
		if h := normalizeMarketplaceChecksum(manifest.ArtifactHash); h != "" {
			if sum, herr := ComputeSHA256(req.FilePath); herr == nil && strings.EqualFold(sum, h) {
				covered = true
			}
		}
	}
	if err := requireDigestCoveredMigrations(manifest, covered); err != nil {
		return nil, err
	}
	fromVersion, _, fvErr := data.NewPluginRepo(imp.db).GetInstalledPluginVersion(ctx, manifest.ID)
	if fvErr != nil {
		fromVersion = ""
	}
	dataUpgrade, err := migrateDataForInstall(ctx, manifest, tempDir, fromVersion)
	if err != nil {
		return nil, err
	}
	importOK := false
	defer func() {
		if !importOK {
			undoDataMigration(dataUpgrade, manifest.ID)
		}
	}()

	// Move to permanent location
	permanentDir := filepath.Join(imp.pluginBaseDir, manifest.ID, manifest.Version)
	if err := os.RemoveAll(permanentDir); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to clean existing directory: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(permanentDir), 0755); err != nil {
		return nil, fmt.Errorf("failed to create plugin directory: %w", err)
	}

	if err := imp.renameDir(tempDir, permanentDir); err != nil {
		return nil, fmt.Errorf("failed to move plugin to permanent location: %w", err)
	}

	result.ExtractedPath = permanentDir

	// Persist to database
	installOpts := InstallOptions{
		InstalledFromURL: fmt.Sprintf("file://%s", req.FilePath),
		SHA256:           "", // Not available for manual imports
		TrustLevel:       req.TrustLevel,
		Uploader:         req.Uploader,
	}

	if err := PersistManifest(ctx, imp.db, manifest, installOpts); err != nil {
		// Cleanup on database failure
		os.RemoveAll(permanentDir)
		return nil, fmt.Errorf("failed to persist plugin: %w", err)
	}

	importOK = true
	log.Infof("[Importer] Successfully imported plugin %s v%s", manifest.Name, manifest.Version)
	return result, nil
}

// extractArchive extracts a plugin archive to the destination directory
func (imp *Importer) extractArchive(archivePath, destDir string, format ImportFormat) error {
	switch format {
	case ImportFormatZip:
		return imp.extractZip(archivePath, destDir)
	case ImportFormatTarGz:
		return imp.extractTarGz(archivePath, destDir)
	default:
		return fmt.Errorf("unsupported archive format: %s", format)
	}
}

// extractBudget tracks the total decompressed output of one extraction so a
// small archive can't expand into a disk-filling bomb. Not safe for
// concurrent use; each extraction gets its own.
type extractBudget struct {
	remaining int64
}

func (imp *Importer) newExtractBudget() *extractBudget {
	limit := imp.maxExtractedBytes
	if limit <= 0 {
		limit = maxExtractedPluginBytes
	}
	return &extractBudget{remaining: limit}
}

// copy streams src into dst, failing loudly (never truncating silently) once
// the archive's total decompressed output exceeds the budget.
func (b *extractBudget) copy(dst io.Writer, src io.Reader) error {
	n, err := io.Copy(dst, io.LimitReader(src, b.remaining+1))
	if err != nil {
		return err
	}
	b.remaining -= n
	if b.remaining < 0 {
		return fmt.Errorf("archive decompresses beyond the allowed size and exceeds the extraction limit")
	}
	return nil
}

// archiveEntryTarget resolves an archive entry name to its path under
// destDir, refusing anything that escapes it. A directory entry naming the
// root itself ("./", as `tar -C dir -czf x.tgz .` writes first) reports
// isRoot so the caller skips it; any other entry naming the root is refused
// (ut-docs#4563).
func archiveEntryTarget(destDir, name string, isDir bool) (target string, isRoot bool, err error) {
	root := filepath.Clean(destDir)
	target = filepath.Join(root, name)
	if target == root && isDir {
		return target, true, nil
	}
	if !strings.HasPrefix(target, root+string(os.PathSeparator)) {
		return "", false, fmt.Errorf("illegal file path in archive: %s", name)
	}
	return target, false, nil
}

// extractZip extracts a ZIP archive with security checks
func (imp *Importer) extractZip(archivePath, destDir string) error {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("failed to open zip: %w", err)
	}
	defer reader.Close()

	budget := imp.newExtractBudget()
	for _, file := range reader.File {
		// Security: prevent path traversal
		target, isRoot, err := archiveEntryTarget(destDir, file.Name, file.FileInfo().IsDir())
		if err != nil {
			return err
		}
		if isRoot {
			continue
		}

		if file.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return fmt.Errorf("failed to create directory: %w", err)
			}
			continue
		}

		// Create parent directories
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return fmt.Errorf("failed to create parent directory: %w", err)
		}

		// Extract file
		outFile, err := os.OpenFile(target, os.O_CREATE|os.O_RDWR|os.O_TRUNC, file.Mode())
		if err != nil {
			return fmt.Errorf("failed to create file: %w", err)
		}

		rc, err := file.Open()
		if err != nil {
			outFile.Close()
			return fmt.Errorf("failed to open file in archive: %w", err)
		}

		err = budget.copy(outFile, rc)
		rc.Close()
		outFile.Close()

		if err != nil {
			return fmt.Errorf("failed to write file: %w", err)
		}
	}

	return nil
}

// extractTarGz extracts a tar.gz archive with security checks
func (imp *Importer) extractTarGz(archivePath, destDir string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("failed to open archive: %w", err)
	}
	defer file.Close()

	gzReader, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("failed to create gzip reader: %w", err)
	}
	defer gzReader.Close()

	tarReader := tar.NewReader(gzReader)

	budget := imp.newExtractBudget()
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("failed to read tar entry: %w", err)
		}

		// Security: prevent path traversal
		target, isRoot, err := archiveEntryTarget(destDir, header.Name, header.Typeflag == tar.TypeDir)
		if err != nil {
			return err
		}
		if isRoot {
			continue
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return fmt.Errorf("failed to create directory: %w", err)
			}
		case tar.TypeReg:
			dir := filepath.Dir(target)
			if err := os.MkdirAll(dir, 0755); err != nil {
				return fmt.Errorf("failed to create parent directory: %w", err)
			}

			outFile, err := os.OpenFile(target, os.O_CREATE|os.O_RDWR, os.FileMode(header.Mode))
			if err != nil {
				return fmt.Errorf("failed to create file: %w", err)
			}

			if err := budget.copy(outFile, tarReader); err != nil {
				outFile.Close()
				return fmt.Errorf("failed to write file: %w", err)
			}
			outFile.Close()
		}
	}

	return nil
}

// checkDiskBudget verifies disk space constraints
func (imp *Importer) checkDiskBudget(pluginID, version, extractedPath string) error {
	// Calculate size of extracted plugin
	var totalSize int64
	err := filepath.Walk(extractedPath, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			totalSize += info.Size()
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to calculate plugin size: %w", err)
	}

	// Check total plugin directory size
	pluginDir := filepath.Join(imp.pluginBaseDir, pluginID)
	var existingSize int64
	if _, err := os.Stat(pluginDir); err == nil {
		filepath.Walk(pluginDir, func(_ string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				existingSize += info.Size()
			}
			return nil
		})
	}

	// Simple budget: max 1 GB per plugin (including all versions)
	maxPluginSize := int64(1024 * 1024 * 1024) // 1 GB
	if existingSize+totalSize > maxPluginSize {
		return fmt.Errorf("plugin storage would exceed 1 GB limit (current: %d, new: %d)", existingSize, totalSize)
	}

	return nil
}

// detectFormat detects archive format from file extension
func detectFormat(filePath string) ImportFormat {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".zip":
		return ImportFormatZip
	case ".gz":
		// Check if it's .tar.gz
		if strings.HasSuffix(strings.ToLower(filePath), ".tar.gz") {
			return ImportFormatTarGz
		}
		return ImportFormatTarGz
	default:
		// Default to tar.gz for .utplugin or unknown extensions
		return ImportFormatTarGz
	}
}
