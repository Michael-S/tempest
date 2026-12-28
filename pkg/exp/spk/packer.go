package spk

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	pkgcapnp "zenhack.net/go/tempest/capnp/package"

	"capnproto.org/go/capnp/v3"
)

const (
	// MaxDefinedApiVersion is the highest Sandstorm app API version this
	// implementation knows about (MAX_DEFINED_APIVERSION in Sandstorm's spk).
	MaxDefinedApiVersion = 0

	maxPackedFileSize = 1 << 29
)

// ErrFileListMissing is returned by Pack when the package definition names a
// fileList that does not exist yet. The reference spk prints an informational
// message and exits 0 in this case; the CLI uses this sentinel to do the same.
var ErrFileListMissing = errors.New("file list does not exist")

// MissingFileListError names the missing fileList path.
type MissingFileListError struct {
	Path string
}

func (e *MissingFileListError) Error() string {
	return fmt.Sprintf("%q does not exist. Have you run `spk dev` yet?", e.Path)
}

func (e *MissingFileListError) Is(target error) bool {
	return target == ErrFileListMissing
}

// PackOptions controls package packing.
type PackOptions struct {
	// PkgDefFile is the package definition path. Defaults to
	// sandstorm-pkgdef.capnp.
	PkgDefFile string

	// PkgDefVar is the constant in PkgDefFile. Defaults to pkgdef.
	PkgDefVar string

	// ImportPaths are extra schema include directories for capnp.
	ImportPaths []string

	// KeyringPath is the keyring file to sign with. Required.
	KeyringPath string

	// HTTPBridgePath is the sandstorm-http-bridge binary to embed. Empty
	// resolves it from SANDSTORM_HTTP_BRIDGE, the include directories, PATH,
	// or the standard Sandstorm install.
	HTTPBridgePath string

	// Stderr receives non-fatal warnings (irregular files). Defaults to
	// os.Stderr.
	Stderr io.Writer

	// Now supplies the modification time for synthesized directories.
	// Defaults to time.Now.
	Now func() time.Time
}

// DefaultImportPaths returns the schema include directories used when the
// caller does not pass -I: $SANDSTORM_INCLUDE, the standard Sandstorm install
// include dir, and the system include dirs, keeping only existing directories.
func DefaultImportPaths() []string {
	var candidates []string
	if p := os.Getenv("SANDSTORM_INCLUDE"); p != "" {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, SandstormCapnpPath, "/usr/local/include", "/usr/include")
	var ret []string
	seen := map[string]bool{}
	for _, p := range candidates {
		if seen[p] {
			continue
		}
		seen[p] = true
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			ret = append(ret, p)
		}
	}
	return ret
}

// FindHTTPBridge locates sandstorm-http-bridge for packing.
func FindHTTPBridge(importPaths []string) (string, error) {
	var candidates []string
	if p := os.Getenv("SANDSTORM_HTTP_BRIDGE"); p != "" {
		candidates = append(candidates, p)
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "sandstorm-http-bridge"),
			filepath.Join(dir, "..", "bin", "sandstorm-http-bridge"),
			filepath.Join(dir, "..", "usr", "bin", "sandstorm-http-bridge"),
		)
	}
	for _, inc := range importPaths {
		if strings.HasSuffix(inc, "/usr/include") {
			prefix := strings.TrimSuffix(inc, "/usr/include")
			candidates = append(candidates,
				filepath.Join(prefix, "bin", "sandstorm-http-bridge"),
				filepath.Join(prefix, "usr", "bin", "sandstorm-http-bridge"),
			)
		}
	}
	if p, err := exec.LookPath("sandstorm-http-bridge"); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, "/opt/sandstorm/latest/bin/sandstorm-http-bridge")
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && info.Mode().IsRegular() {
			return c, nil
		}
	}
	return "", errors.New("cannot find sandstorm-http-bridge; set SANDSTORM_HTTP_BRIDGE to its path")
}

// BuildPackage builds and signs an .spk in memory.
func BuildPackage(opts PackOptions) (AppID, []byte, error) {
	var zero AppID
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PkgDefFile == "" {
		opts.PkgDefFile = "sandstorm-pkgdef.capnp"
	}
	if opts.PkgDefVar == "" {
		opts.PkgDefVar = "pkgdef"
	}
	if _, err := os.Stat(opts.PkgDefFile); err != nil {
		if os.IsNotExist(err) {
			return zero, nil, fmt.Errorf("%s: not found", opts.PkgDefFile)
		}
		return zero, nil, fmt.Errorf("%s: %w", opts.PkgDefFile, err)
	}

	importPaths := append([]string{}, opts.ImportPaths...)
	importPaths = append(importPaths, DefaultImportPaths()...)
	pkgDef, err := ReadPackageDefinitionWithStderr(opts.PkgDefFile, opts.PkgDefVar, importPaths, opts.Stderr)
	if err != nil {
		return zero, nil, fmt.Errorf("%s: %w", opts.PkgDefFile, err)
	}
	manifest, err := pkgDef.Manifest()
	if err != nil {
		return zero, nil, fmt.Errorf("%s: %w", opts.PkgDefFile, err)
	}
	if err := validatePkgDefManifest(manifest); err != nil {
		return zero, nil, fmt.Errorf("%s: %w", opts.PkgDefFile, err)
	}
	idText, err := pkgDef.Id()
	if err != nil {
		return zero, nil, fmt.Errorf("%s: %w", opts.PkgDefFile, err)
	}
	var appID AppID
	if err := appID.UnmarshalText([]byte(idText)); err != nil {
		return zero, nil, fmt.Errorf("invalid app id %q: %w", idText, err)
	}
	keyring, err := LoadKeyring(opts.KeyringPath)
	if err != nil {
		return zero, nil, err
	}
	key, err := keyring.GetKey(appID)
	if err != nil {
		if errors.Is(err, ErrKeyNotFound) {
			return zero, nil, fmt.Errorf("%s: key not found in keyring", idText)
		}
		return zero, nil, err
	}

	bridgePath, err := resolvePackBridge(opts, importPaths)
	if err != nil {
		return zero, nil, err
	}

	p := &packer{
		opts:         opts,
		pkgDef:       pkgDef,
		manifest:     manifest,
		sourceDir:    "",
		now:          opts.Now().UnixNano(),
		bridgePath:   bridgePath,
		hasBridgeCfg: pkgDef.HasBridgeConfig(),
	}
	if dir := filepath.Dir(opts.PkgDefFile); dir != "." && dir != "" {
		p.sourceDir = dir
	}
	sourceMap, err := p.loadSourceMap()
	if err != nil {
		return zero, nil, err
	}
	p.sourceMap = sourceMap

	root, err := p.buildTree()
	if err != nil {
		return zero, nil, err
	}
	if err := p.checkArchiveSize(root); err != nil {
		return zero, nil, err
	}
	archive, err := p.makeArchive(root)
	if err != nil {
		return zero, nil, err
	}
	var buf bytes.Buffer
	if err := PackInto(&buf, key, archive); err != nil {
		return zero, nil, err
	}
	return appID, buf.Bytes(), nil
}

func resolvePackBridge(opts PackOptions, importPaths []string) (string, error) {
	if opts.HTTPBridgePath != "" {
		if info, err := os.Stat(opts.HTTPBridgePath); err != nil {
			return "", fmt.Errorf("sandstorm-http-bridge %s: %w", opts.HTTPBridgePath, err)
		} else if !info.Mode().IsRegular() {
			return "", fmt.Errorf("sandstorm-http-bridge %s is not a regular file", opts.HTTPBridgePath)
		}
		return opts.HTTPBridgePath, nil
	}
	return FindHTTPBridge(importPaths)
}

// Pack builds a signed package and writes it to out.
func Pack(opts PackOptions, out io.Writer) (AppID, error) {
	appID, data, err := BuildPackage(opts)
	if err != nil {
		return appID, err
	}
	if _, err := out.Write(data); err != nil {
		return appID, err
	}
	return appID, nil
}

func validatePkgDefManifest(manifest pkgcapnp.Manifest) error {
	if !manifest.HasAppTitle() {
		return errors.New("missing `appTitle`\nUnder pkgdef.manifest, add something like `appTitle = (defaultText = \"My App\")`.")
	}
	if !manifest.HasAppMarketingVersion() {
		return errors.New("missing `appMarketingVersion`\nUnder pkgdef.manifest, add something like `appMarketingVersion = (defaultText = \"0.0.0\")`.")
	}
	minVer := manifest.MinApiVersion()
	maxVer := manifest.MaxApiVersion()
	if minVer > MaxDefinedApiVersion {
		return fmt.Errorf("The minimum API version this app claims it can run on is %d, but the maximum API version known to this version of spk is %d.\nPlease upgrade sandstorm to the latest version to pack this app.", minVer, MaxDefinedApiVersion)
	}
	if maxVer > MaxDefinedApiVersion {
		return fmt.Errorf("The maximum API version this app claims it can run on is %d, but the maximum API version known to this version of spk is %d.\nPlease upgrade sandstorm to the latest version.", maxVer, MaxDefinedApiVersion)
	}
	if minVer > maxVer {
		return fmt.Errorf("Your manifest specifies a maxApiVersion of %d which is less than its minApiVersion of %d.\nPlease correct this.", maxVer, minVer)
	}
	data, err := marshalRoot(manifest.ToPtr())
	if err != nil {
		return err
	}
	// The reference compares capnp totalSize().wordCount (without the stream
	// framing header) against the limit.
	words := uint64(len(data)) / 8
	if words > pkgcapnp.Manifest_sizeLimitInWords {
		return errors.New("Your app metadata is too large. Metadata must be less than 8MB in total -- including icons, screenshots, licenses, etc. -- and should be much smaller than that in order to ensure an acceptable experience for users browsing the app store on slow connections.")
	}
	return nil
}

func marshalRoot(root capnp.Ptr) ([]byte, error) {
	msg, _, err := capnp.NewMessage(capnp.SingleSegment(nil))
	if err != nil {
		return nil, err
	}
	if err := msg.SetRoot(root); err != nil {
		return nil, err
	}
	return msg.Marshal()
}

type sourceMapping struct {
	PackagePath string
	SourcePath  string
	HidePaths   []string
}

type fileMapping struct {
	sourcePaths     []string
	virtualChildren []string
}

type archiveNode struct {
	children map[string]*archiveNode
	isData   bool
	data     []byte
	target   string
}

func newArchiveNode() *archiveNode {
	return &archiveNode{children: map[string]*archiveNode{}}
}

func (n *archiveNode) child(name string) *archiveNode {
	if c, ok := n.children[name]; ok {
		return c
	}
	c := newArchiveNode()
	n.children[name] = c
	return c
}

func (n *archiveNode) followPath(path string) *archiveNode {
	if path == "" {
		return n
	}
	parts := strings.Split(path, "/")
	cur := n
	for _, part := range parts {
		cur = cur.child(part)
	}
	return cur
}

func (n *archiveNode) setData(data []byte) {
	n.isData = true
	n.data = data
	n.target = ""
}

type packer struct {
	opts         PackOptions
	pkgDef       pkgcapnp.PackageDefinition
	manifest     pkgcapnp.Manifest
	sourceMap    []sourceMapping
	sourceDir    string
	now          int64
	bridgePath   string
	hasBridgeCfg bool
}

func (p *packer) loadSourceMap() ([]sourceMapping, error) {
	sm, err := p.pkgDef.SourceMap()
	if err != nil {
		return nil, err
	}
	list, err := sm.SearchPath()
	if err != nil {
		return nil, err
	}
	ret := make([]sourceMapping, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		m := list.At(i)
		var mapping sourceMapping
		if v, err := m.PackagePath(); err == nil {
			mapping.PackagePath = v
		}
		if v, err := m.SourcePath(); err == nil {
			mapping.SourcePath = v
		}
		hides, err := m.HidePaths()
		if err != nil {
			return nil, err
		}
		for j := 0; j < hides.Len(); j++ {
			h, err := hides.At(j)
			if err != nil {
				return nil, err
			}
			mapping.HidePaths = append(mapping.HidePaths, h)
		}
		ret = append(ret, mapping)
	}
	return ret, nil
}

func (p *packer) mapFile(name string) fileMapping {
	var ret fileMapping
	for _, m := range p.sourceMap {
		subPath, ok := tryRemovePathPrefix(name, m.PackagePath)
		if ok {
			if subPath != "" {
				hidden := false
				for _, hide := range m.HidePaths {
					if _, ok := tryRemovePathPrefix(subPath, hide); ok {
						hidden = true
						break
					}
				}
				if hidden {
					continue
				}
			}
			candidate := joinPaths(m.SourcePath, subPath)
			candidate = joinPaths(p.sourceDir, candidate)
			info, err := os.Lstat(candidate)
			if err == nil {
				if name == "" && info.Mode()&os.ModeSymlink != 0 {
					if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
						candidate = resolved
					}
				}
				ret.sourcePaths = append(ret.sourcePaths, candidate)
			}
		} else if child, ok := tryRemovePathPrefix(m.PackagePath, name); ok && child != "" {
			if idx := strings.IndexByte(child, '/'); idx >= 0 {
				ret.virtualChildren = append(ret.virtualChildren, child[:idx])
			} else {
				ret.virtualChildren = append(ret.virtualChildren, child)
			}
		}
	}
	return ret
}

func joinPaths(a, b string) string {
	if strings.HasPrefix(b, "/") {
		return b
	}
	if a == "" || strings.HasSuffix(a, "/") || b == "" {
		return a + b
	}
	return a + "/" + b
}

func tryRemovePathPrefix(path, prefix string) (string, bool) {
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	if prefix == "" {
		if strings.HasPrefix(path, "/") {
			return "", false
		}
		return path, true
	}
	if len(path) == len(prefix) {
		return "", true
	}
	if path[len(prefix)] == '/' {
		return path[len(prefix)+1:], true
	}
	return "", false
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (p *packer) buildTree() (*archiveNode, error) {
	root := newArchiveNode()
	root.followPath("dev")
	root.followPath("tmp")
	root.followPath("var")
	root.followPath("proc").followPath("cpuinfo").setData(nil)

	if p.pkgDef.HasFileList() {
		fileList, err := p.pkgDef.FileList()
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(fileList); err != nil {
			if os.IsNotExist(err) {
				return nil, &MissingFileListError{Path: fileList}
			}
			return nil, err
		}
		data, err := os.ReadFile(fileList)
		if err != nil {
			return nil, err
		}
		for _, line := range splitLines(data) {
			if err := p.addNode(root, line, false); err != nil {
				return nil, err
			}
		}
	}
	always, err := p.pkgDef.AlwaysInclude()
	if err != nil {
		return nil, err
	}
	for i := 0; i < always.Len(); i++ {
		line, err := always.At(i)
		if err != nil {
			return nil, err
		}
		if err := p.addNode(root, line, true); err != nil {
			return nil, err
		}
	}
	return root, nil
}

func (p *packer) addNode(root *archiveNode, path string, recursive bool) error {
	if strings.HasPrefix(path, "/") {
		return fmt.Errorf("Destination (in-package) path must not start with '/': %s", path)
	}
	if path == "." {
		path = ""
	}
	node := root.followPath(path)
	switch path {
	case "sandstorm-manifest":
		data, err := marshalRoot(p.manifest.ToPtr())
		if err != nil {
			return err
		}
		node.setData(data)
		return nil
	case "sandstorm-http-bridge-config":
		bridgeConfig, err := p.pkgDef.BridgeConfig()
		if err != nil {
			return err
		}
		data, err := marshalRoot(bridgeConfig.ToPtr())
		if err != nil {
			return err
		}
		node.setData(data)
		return nil
	case "sandstorm-http-bridge":
		node.target = p.bridgePath
		node.isData = false
		return nil
	case "proc/cpuinfo":
		node.setData(nil)
		return nil
	}
	if path == "" && recursive {
		if err := p.addNode(root, "sandstorm-manifest", true); err != nil {
			return err
		}
		if p.hasBridgeCfg || p.continueCommandIsHttpBridge() {
			if err := p.addNode(root, "sandstorm-http-bridge-config", true); err != nil {
				return err
			}
			if err := p.addNode(root, "sandstorm-http-bridge", true); err != nil {
				return err
			}
		}
	}
	mapping := p.mapFile(path)
	if len(mapping.sourcePaths) == 0 && len(mapping.virtualChildren) == 0 {
		return fmt.Errorf("No file found to satisfy requirement: %s", path)
	}
	return p.initNode(node, path, mapping, recursive)
}

func (p *packer) initNode(node *archiveNode, srcPath string, mapping fileMapping, recursive bool) error {
	if len(mapping.sourcePaths) == 0 && len(mapping.virtualChildren) == 0 {
		return nil
	}
	if recursive && (len(mapping.sourcePaths) == 0 || isDirectory(mapping.sourcePaths[0])) {
		seen := map[string]struct{}{}
		for _, child := range mapping.virtualChildren {
			seen[child] = struct{}{}
		}
		for _, target := range mapping.sourcePaths {
			if !isDirectory(target) {
				continue
			}
			entries, err := os.ReadDir(target)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				name := entry.Name()
				if name != "." && name != ".." {
					seen[name] = struct{}{}
				}
			}
		}
		names := make([]string, 0, len(seen))
		for name := range seen {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, child := range names {
			subPath := child
			if srcPath != "" {
				subPath = srcPath + "/" + child
			}
			subMapping := p.mapFile(subPath)
			if err := p.initNode(node.child(child), subPath, subMapping, recursive); err != nil {
				return err
			}
		}
	}
	if len(mapping.sourcePaths) > 0 {
		node.target = mapping.sourcePaths[0]
	}
	return nil
}

func (p *packer) continueCommandIsHttpBridge() bool {
	cmd, err := p.manifest.ContinueCommand()
	if err != nil {
		return false
	}
	argv, err := cmd.Argv()
	if err != nil || argv.Len() == 0 {
		return false
	}
	exe, err := argv.At(0)
	if err != nil {
		return false
	}
	return exe == "/sandstorm-http-bridge" ||
		exe == "./sandstorm-http-bridge" ||
		exe == "sandstorm-http-bridge"
}

func splitLines(data []byte) []string {
	var ret []string
	var line strings.Builder
	flush := func() {
		if s := strings.TrimSpace(line.String()); s != "" {
			ret = append(ret, s)
		}
		line.Reset()
	}
	for i := 0; i < len(data); i++ {
		c := data[i]
		switch c {
		case '\n':
			flush()
		case '#':
			for i < len(data) && data[i] != '\n' {
				i++
			}
			flush()
		default:
			line.WriteByte(c)
		}
	}
	if line.Len() > 0 {
		flush()
	}
	return ret
}

func (p *packer) makeArchive(root *archiveNode) (pkgcapnp.Archive, error) {
	_, seg, err := capnp.NewMessage(capnp.SingleSegment(nil))
	if err != nil {
		return pkgcapnp.Archive{}, err
	}
	archive, err := pkgcapnp.NewRootArchive(seg)
	if err != nil {
		return pkgcapnp.Archive{}, err
	}
	files, err := archive.NewFiles(int32(len(root.children)))
	if err != nil {
		return pkgcapnp.Archive{}, err
	}
	if err := p.fillChildren(files, root); err != nil {
		return pkgcapnp.Archive{}, err
	}
	return archive, nil
}

func (p *packer) fillChildren(files pkgcapnp.Archive_File_List, node *archiveNode) error {
	names := make([]string, 0, len(node.children))
	for name := range node.children {
		names = append(names, name)
	}
	sort.Strings(names)
	for i, name := range names {
		file := files.At(i)
		if err := file.SetName(name); err != nil {
			return err
		}
		if err := p.fillFile(file, node.children[name]); err != nil {
			return err
		}
	}
	return nil
}

func (p *packer) fillFile(file pkgcapnp.Archive_File, node *archiveNode) error {
	if node.isData {
		file.SetLastModificationTimeNs(0)
		return file.SetRegular(node.data)
	}
	if node.target == "" {
		file.SetLastModificationTimeNs(p.now)
		children, err := file.NewDirectory(int32(len(node.children)))
		if err != nil {
			return err
		}
		return p.fillChildren(children, node)
	}
	info, err := os.Lstat(node.target)
	if err != nil {
		return err
	}
	file.SetLastModificationTimeNs(info.ModTime().UnixNano())
	mode := info.Mode()
	switch {
	case mode.IsRegular():
		if info.Size() >= maxPackedFileSize {
			return fmt.Errorf("%s: file too large. The spk format currently only supports files up to 512MB in size. Please let the Sandstorm developers know if you have a strong reason for needing larger files.", node.target)
		}
		data, err := os.ReadFile(node.target)
		if err != nil {
			return err
		}
		if mode&0100 != 0 {
			return file.SetExecutable(data)
		}
		return file.SetRegular(data)
	case mode&os.ModeSymlink != 0:
		target, err := os.Readlink(node.target)
		if err != nil {
			return err
		}
		return file.SetSymlink(target)
	case mode.IsDir():
		children, err := file.NewDirectory(int32(len(node.children)))
		if err != nil {
			return err
		}
		return p.fillChildren(children, node)
	default:
		fmt.Fprintf(p.opts.Stderr, "Cannot pack irregular file: %s\n", node.target)
		return file.SetRegular([]byte{})
	}
}

func (p *packer) checkArchiveSize(root *archiveNode) error {
	return nil
}
