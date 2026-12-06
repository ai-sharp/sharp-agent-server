package hermes

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"sharp-agent-server/config"
	"sharp-agent-server/infra/store/sqlite/store"
)

var workspacePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

type Workspace struct {
	Client    *Client
	Files     *os.Root
	catalog   *modelCatalog
	providers *providerConfig
}

type Workspaces struct {
	entries          map[string]Workspace
	invitations      map[[32]byte]string
	openRegistration []string
}

func NewWorkspaces(ctx context.Context, sources []config.Workspace, storage store.Storage) (*Workspaces, error) {
	if len(sources) == 0 || len(sources) > 256 {
		return nil, errors.New("configure 1 to 256 dedicated Hermes workspaces")
	}
	workspaces := &Workspaces{entries: make(map[string]Workspace), invitations: make(map[[32]byte]string)}
	success := false
	defer func() {
		if !success {
			workspaces.Close()
		}
	}()

	origins := make(map[string]bool)
	keys := make(map[string]bool)
	for _, cfg := range sources {
		if cfg.RegistrationCode != "" {
			digest := sha256.Sum256([]byte(cfg.RegistrationCode))
			if len(cfg.RegistrationCode) < 24 || len(cfg.RegistrationCode) > 256 || workspaces.invitations[digest] != "" {
				return nil, errors.New("invalid or duplicate workspace registration code")
			}
			workspaces.invitations[digest] = cfg.ID
		}
		if cfg.OpenRegistration {
			if cfg.RegistrationCode != "" {
				return nil, errors.New("open registration and invitation cannot target the same workspace")
			}
			workspaces.openRegistration = append(workspaces.openRegistration, cfg.ID)
		}
		origin := strings.TrimRight(cfg.Origin, "/")
		if _, exists := workspaces.entries[cfg.ID]; !workspacePattern.MatchString(cfg.ID) ||
			strings.TrimSpace(cfg.Title) == "" || exists || origins[origin] {
			return nil, errors.New("invalid or duplicate workspace, title, or Hermes origin")
		}
		client, err := New(origin, cfg.Key)
		if err != nil {
			return nil, err
		}
		if keys[cfg.Key] {
			return nil, errors.New("each workspace needs a distinct Hermes bearer key")
		}
		keys[cfg.Key] = true
		var files *os.Root
		if cfg.FilesRoot != "" {
			files, err = workspaces.openRoot(cfg.FilesRoot)
			if err != nil {
				return nil, err
			}
		}
		workspace := Workspace{Client: client, Files: files, catalog: newModelCatalog(cfg.ID, origin)}
		workspaces.entries[cfg.ID] = workspace
		if cfg.ProviderRoot != "" {
			root, err := workspaces.openRoot(cfg.ProviderRoot)
			if err != nil {
				return nil, err
			}
			workspace.providers = &providerConfig{root: root}
			workspaces.entries[cfg.ID] = workspace
		}
		origins[origin] = true
		if err := storage.Workspaces.Upsert_Workspace(ctx, cfg.ID, cfg.Title); err != nil {
			return nil, err
		}
	}
	success = true
	return workspaces, nil
}

func (s *Workspaces) OpenRegistrationIDs() []string {
	return slices.Clone(s.openRegistration)
}

func (s *Workspaces) Invitation(code string) string {
	digest := sha256.Sum256([]byte(code))
	var id string
	for candidate, workspace := range s.invitations {
		if subtle.ConstantTimeCompare(digest[:], candidate[:]) == 1 {
			id = workspace
		}
	}
	return id
}

func (s *Workspaces) openRoot(path string) (*os.Root, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("workspace file root must be absolute")
	}
	dir, err := filepath.EvalSymlinks(path)
	if err != nil || dir == filepath.Dir(dir) {
		return nil, errors.New("invalid workspace root")
	}
	var roots []*os.Root
	for _, existing := range s.entries {
		roots = append(roots, existing.Files)
		if existing.providers != nil {
			roots = append(roots, existing.providers.root)
		}
	}
	for _, root := range roots {
		if root == nil {
			continue
		}
		forward, forwardErr := filepath.Rel(dir, root.Name())
		back, backErr := filepath.Rel(root.Name(), dir)
		if forwardErr == nil && filepath.IsLocal(forward) || backErr == nil && filepath.IsLocal(back) {
			return nil, errors.New("workspace file roots overlap")
		}
	}
	return os.OpenRoot(dir)
}

func (s *Workspaces) Get(id string) (Workspace, bool) {
	workspace, ok := s.entries[id]
	return workspace, ok
}

func (s *Workspaces) IDs() []string {
	ids := make([]string, 0, len(s.entries))
	for id := range s.entries {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (s *Workspaces) Ready(ctx context.Context) error {
	probe, cancel := context.WithCancel(ctx)
	defer cancel()
	slots := make(chan struct{}, 32)
	var workers sync.WaitGroup
	var fail sync.Once
	var result error
	gateways := make(map[string]bool)
schedule:
	for _, workspace := range s.entries {
		origin := *workspace.Client.base
		if strings.HasPrefix(origin.Path, "/p/") {
			origin.Path = ""
		}
		if gateways[origin.String()] {
			continue
		}
		gateways[origin.String()] = true
		select {
		case slots <- struct{}{}:
		case <-probe.Done():
			break schedule
		}
		workers.Go(func() {
			defer func() { <-slots }()
			if err := workspace.Client.Capabilities(probe); err != nil {
				fail.Do(func() {
					result = err
					cancel()
				})
			}
		})
	}
	workers.Wait()
	if result != nil {
		return result
	}
	return ctx.Err()
}

func (s *Workspaces) Close() {
	for _, workspace := range s.entries {
		if workspace.Files != nil {
			_ = workspace.Files.Close()
		}
		if workspace.providers != nil {
			_ = workspace.providers.root.Close()
		}
	}
}
