package server

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/synctune-open/sql-not-so-lite/internal/activity"
	"github.com/synctune-open/sql-not-so-lite/internal/catalog"
	"github.com/synctune-open/sql-not-so-lite/internal/config"
	"github.com/synctune-open/sql-not-so-lite/internal/etcqlite"
	"github.com/synctune-open/sql-not-so-lite/internal/replicator"
	"github.com/synctune-open/sql-not-so-lite/internal/scanner"
	"github.com/synctune-open/sql-not-so-lite/internal/schema"
	"github.com/synctune-open/sql-not-so-lite/internal/service"
)

//go:embed all:static
var staticFiles embed.FS

type HTTPServer struct {
	svc               *service.DatabaseService
	server            *http.Server
	port              int
	startTime         time.Time
	catalog           *catalog.Catalog
	cfg               *config.Config
	scanMu            sync.Mutex
	scanStatusMu      sync.RWMutex
	scanInProgress    bool
	scanCtx           context.Context
	scanCancel        context.CancelFunc
	inspectionMu      sync.Mutex
	inspectionReady   bool
	inspectionInitErr error
	sensitiveConsent  sync.Map
	gate              *activity.Gate
	updates           UpdateController
	listening         chan struct{}
}

var (
	ErrScanInProgress  = errors.New("scan already in progress")
	ErrInvalidScanPath = errors.New("invalid scan path")
)

const discoveredQueryTimeout = 10 * time.Second

type ScanFileResult struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	SourcePath    string `json:"source_path"`
	SizeBytes     int64  `json:"size_bytes"`
	SQLiteVersion string `json:"sqlite_version"`
	Priority      string `json:"priority"`
	GitHubRepo    string `json:"github_repo"`
}

type ScanResult struct {
	Scanned int              `json:"scanned"`
	Files   []ScanFileResult `json:"files"`
}

func NewHTTPServer(svc *service.DatabaseService, port int, cat *catalog.Catalog, cfg *config.Config) *HTTPServer {
	scanCtx, scanCancel := context.WithCancel(context.Background())
	return &HTTPServer{
		svc:        svc,
		port:       port,
		startTime:  time.Now(),
		catalog:    cat,
		cfg:        cfg,
		scanCtx:    scanCtx,
		scanCancel: scanCancel,
		listening:  make(chan struct{}),
	}
}

// SetGate makes every API operation count as activity that a restart waits for.
func (s *HTTPServer) SetGate(gate *activity.Gate) { s.gate = gate }

// Listening is closed once the server accepts connections.
func (s *HTTPServer) Listening() <-chan struct{} { return s.listening }

func (s *HTTPServer) Start() error {
	settings := serverSettings(s.cfg)
	cfg := config.DefaultConfig()
	cfg.Server = settings
	if err := cfg.ValidateNetwork(); err != nil {
		return err
	}
	handler, err := s.Handler()
	if err != nil {
		return err
	}
	s.server = &http.Server{
		Addr:    net.JoinHostPort(settings.BindAddress, strconv.Itoa(s.port)),
		Handler: handler, ReadTimeout: 30 * time.Second, WriteTimeout: 5 * time.Minute, IdleTimeout: 120 * time.Second,
	}
	listener, err := net.Listen("tcp", s.server.Addr)
	if err != nil {
		return err
	}
	log.Printf("HTTP server listening on %s", s.server.Addr)
	close(s.listening)
	return s.server.Serve(listener)
}

func (s *HTTPServer) Handler() (http.Handler, error) {
	if s.cfg != nil {
		if err := s.cfg.ValidateEtcqlite(); err != nil {
			return nil, err
		}
	}
	if err := s.initializeInspections(); err != nil {
		s.inspectionInitErr = err
		log.Printf("Etcqlite inspection cache unavailable: %v", err)
	}
	mux := http.NewServeMux()
	control := func(handler http.HandlerFunc) http.HandlerFunc { return s.corsMiddleware(s.adminMiddleware(handler)) }
	admin := func(handler http.HandlerFunc) http.HandlerFunc { return control(s.activityMiddleware(handler)) }

	// REST API routes
	mux.HandleFunc("/api/databases", admin(s.handleDatabases))
	mux.HandleFunc("/api/databases/", admin(s.handleDatabase))
	mux.HandleFunc("/api/health", control(s.handleHealth))
	mux.HandleFunc("/api/stats", control(s.handleStats))
	mux.HandleFunc("/api/update", control(s.handleUpdate))
	mux.HandleFunc("/api/scan", admin(s.handleScan))
	mux.HandleFunc("/api/discovered", admin(s.handleDiscovered))
	mux.HandleFunc("/api/discovered/", admin(s.handleDiscoveredItem))
	mux.HandleFunc("/api/etcqlite", admin(s.handleEtcqlite))
	mux.HandleFunc("/api/etcqlite/projections", admin(s.handleEtcqliteProjection))
	mux.HandleFunc("/api/auth", s.corsMiddleware(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]bool{"required": serverSettings(s.cfg).AuthToken != ""})
	}))
	mux.HandleFunc("/api/exposures", admin(s.handleExposures))
	mux.HandleFunc("/api/exposures/{alias}", admin(s.handleExposure))
	mux.HandleFunc("/api/exposures/{alias}/token", admin(s.handleExposureToken))
	mux.HandleFunc("/api/data/{alias}", s.corsMiddleware(s.activityMiddleware(s.handleData)))
	mux.HandleFunc("/api/data/{alias}/{table}", s.corsMiddleware(s.activityMiddleware(s.handleData)))
	mux.HandleFunc("/api/", admin(func(w http.ResponseWriter, r *http.Request) { writeError(w, http.StatusNotFound, "not found") }))

	// Serve embedded GUI
	staticFS, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return nil, fmt.Errorf("load embedded GUI: %w", err)
	} else {
		fileServer := http.FileServer(http.FS(staticFS))
		mux.Handle("/", spaHandler(fileServer, staticFS))
	}

	return mux, nil
}

func (s *HTTPServer) Stop(ctx context.Context) error {
	if s.scanCancel != nil {
		s.scanCancel()
		s.scanMu.Lock()
		s.scanMu.Unlock()
	}
	var shutdownErr error
	if s.server != nil {
		shutdownErr = s.server.Shutdown(ctx)
	}
	return errors.Join(shutdownErr, s.closeSensitiveInspections())
}

func spaHandler(fileServer http.Handler, staticFS fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "/" {
			path = "index.html"
		} else {
			path = strings.TrimPrefix(path, "/")
		}

		if _, err := fs.Stat(staticFS, path); err != nil {
			// File not found — serve index.html for SPA routing
			r.URL.Path = "/"
		}
		fileServer.ServeHTTP(w, r)
	})
}

func (s *HTTPServer) corsMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}

		next(w, r)
	}
}

// activityMiddleware lets a pending update wait for running requests, and turns
// new ones away once the restart has begun.
func (s *HTTPServer) activityMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.gate.Enter() {
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusServiceUnavailable, "restarting to apply an update; try again in a few seconds")
			return
		}
		defer s.gate.Exit()
		next(w, r)
	}
}

func (s *HTTPServer) handleDatabases(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		dbs, err := s.svc.ListDatabases(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, dbs)

	case http.MethodPost:
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		info, err := s.svc.CreateDatabase(r.Context(), req.Name)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := s.registerCreatedDatabase(info); err != nil {
			rollbackErr := s.svc.DropDatabase(r.Context(), info.Name)
			if rollbackErr != nil {
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to register database in catalog: %v; rollback failed: %v", err, rollbackErr))
				return
			}
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to register database in catalog: %v", err))
			return
		}
		writeJSON(w, http.StatusCreated, info)

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleDatabase(w http.ResponseWriter, r *http.Request) {
	// Parse path: /api/databases/{name}[/schema|/tables[/{table}[/columns|/rows]]|/query]
	path := strings.TrimPrefix(r.URL.Path, "/api/databases/")
	parts := strings.SplitN(path, "/", 4)
	dbName := parts[0]

	if dbName == "" {
		writeError(w, http.StatusBadRequest, "database name required")
		return
	}

	if len(parts) == 1 {
		s.handleDatabaseCRUD(w, r, dbName)
		return
	}

	switch parts[1] {
	case "schema":
		s.handleSchema(w, r, dbName)
	case "tables":
		tableName := ""
		if len(parts) > 2 {
			tableName = parts[2]
		}
		if len(parts) == 4 {
			switch parts[3] {
			case "columns":
				s.handleColumns(w, r, dbName, tableName)
			case "rows":
				s.handleRows(w, r, dbName, tableName)
			default:
				writeError(w, http.StatusNotFound, "not found")
			}
			return
		}
		s.handleTables(w, r, dbName, tableName)
	case "query":
		s.handleQuery(w, r, dbName)
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

func (s *HTTPServer) handleDatabaseCRUD(w http.ResponseWriter, r *http.Request, dbName string) {
	switch r.Method {
	case http.MethodGet:
		info, err := s.svc.GetDatabaseInfo(r.Context(), dbName)
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, info)

	case http.MethodDelete:
		info, err := s.svc.GetDatabaseInfo(r.Context(), dbName)
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if err := s.svc.DropDatabase(r.Context(), dbName); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := s.catalog.DeleteDiscoveredByPath(info.Path); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("database dropped but catalog cleanup failed: %v", err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleSchema(w http.ResponseWriter, r *http.Request, dbName string) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tables, err := s.svc.GetSchema(r.Context(), dbName)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, tables)
}

func (s *HTTPServer) handleTables(w http.ResponseWriter, r *http.Request, dbName, tableName string) {
	if r.Method == http.MethodPost && tableName == "" {
		var req service.CreateTableRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if err := s.svc.CreateTable(r.Context(), dbName, req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]bool{"success": true})
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if tableName == "" {
		tables, err := s.svc.GetSchema(r.Context(), dbName)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		names := make([]string, len(tables))
		for i, t := range tables {
			names[i] = t.Name
		}
		writeJSON(w, http.StatusOK, map[string][]string{"tables": names})
		return
	}

	limit := 100
	offset := 0
	if l := r.URL.Query().Get("limit"); l != "" {
		if v, err := strconv.Atoi(l); err == nil {
			limit = v
		}
	}
	if o := r.URL.Query().Get("offset"); o != "" {
		if v, err := strconv.Atoi(o); err == nil {
			offset = v
		}
	}

	escapedTable := strings.ReplaceAll(tableName, "\"", "\"\"")
	sql := fmt.Sprintf("SELECT * FROM \"%s\" LIMIT %d OFFSET %d", escapedTable, limit, offset)
	result, err := s.svc.Query(r.Context(), dbName, sql, nil, 0, 0)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *HTTPServer) handleColumns(w http.ResponseWriter, r *http.Request, dbName, tableName string) {
	if tableName == "" {
		writeError(w, http.StatusBadRequest, "table name required")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	switch r.Method {
	case http.MethodPost:
		var column service.ColumnDefinition
		if err := decoder.Decode(&column); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if err := s.svc.AddColumn(r.Context(), dbName, tableName, column); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]bool{"success": true})
	case http.MethodPut:
		var req service.EditColumnRequest
		if err := decoder.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if err := s.svc.EditColumn(r.Context(), dbName, tableName, req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleRows(w http.ResponseWriter, r *http.Request, dbName, tableName string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if tableName == "" {
		writeError(w, http.StatusBadRequest, "table name required")
		return
	}

	var req service.InsertRowRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	result, err := s.svc.InsertRow(r.Context(), dbName, tableName, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (s *HTTPServer) registerCreatedDatabase(info *service.DBInfo) error {
	return registerDatabase(s.catalog, info)
}

func registerDatabase(cat *catalog.Catalog, info *service.DBInfo) error {
	fileInfo, err := os.Stat(info.Path)
	if err != nil {
		return fmt.Errorf("read database file: %w", err)
	}
	catalogName, err := availableCatalogName(cat, info.Name, info.Path)
	if err != nil {
		return err
	}
	sqliteVersion, pageSize, _ := scanner.ReadSQLiteHeader(info.Path)
	_, err = cat.UpsertDiscovered(&catalog.DiscoveredDB{
		Name:          catalogName,
		SourcePath:    info.Path,
		SQLiteVersion: sqliteVersion,
		PageSize:      pageSize,
		JournalMode:   scanner.DetectJournalMode(info.Path),
		SizeBytes:     fileInfo.Size(),
		LastModified:  fileInfo.ModTime(),
		Status:        "discovered",
		Priority:      "app_data",
	})
	return err
}

func availableCatalogName(cat *catalog.Catalog, name, path string) (string, error) {
	for suffix := 1; ; suffix++ {
		candidate := name
		if suffix > 1 {
			candidate = fmt.Sprintf("%s (%d)", name, suffix)
		}
		existing, err := cat.GetDiscoveredByName(candidate)
		switch {
		case err == sql.ErrNoRows:
			return candidate, nil
		case err != nil:
			return "", fmt.Errorf("check catalog name: %w", err)
		case existing.SourcePath == path:
			return candidate, nil
		}
	}
}

func (s *HTTPServer) handleQuery(w http.ResponseWriter, r *http.Request, dbName string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		SQL    string   `json:"sql"`
		Params []string `json:"params,omitempty"`
		Limit  int      `json:"limit,omitempty"`
		Offset int      `json:"offset,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	sqlUpper := strings.TrimSpace(strings.ToUpper(req.SQL))
	isQuery := strings.HasPrefix(sqlUpper, "SELECT") ||
		strings.HasPrefix(sqlUpper, "PRAGMA") ||
		strings.HasPrefix(sqlUpper, "EXPLAIN") ||
		strings.HasPrefix(sqlUpper, "WITH")

	if isQuery {
		result, err := s.svc.Query(r.Context(), dbName, req.SQL, req.Params, req.Limit, req.Offset)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, result)
	} else {
		result, err := s.svc.Execute(r.Context(), dbName, req.SQL, req.Params)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func (s *HTTPServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"version": Version,
	})
}

func (s *HTTPServer) handleStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var memStats runtime.MemStats
	runtime.ReadMemStats(&memStats)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"version":          Version,
		"uptime_seconds":   int64(time.Since(s.startTime).Seconds()),
		"active_databases": s.svc.ActiveCount(),
		"memory_alloc":     memStats.Alloc,
		"memory_sys":       memStats.Sys,
		"goroutines":       runtime.NumGoroutine(),
	})
}

// --------------- Discovery / Replication handlers ---------------

func (s *HTTPServer) handleScan(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.scanStatusMu.RLock()
		inProgress := s.scanInProgress
		s.scanStatusMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]bool{"in_progress": inProgress})
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Paths []string `json:"paths"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil && err != io.EOF {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid scan request: %v", err))
		return
	}

	result, err := s.Scan(r.Context(), req.Paths)
	if err != nil {
		switch {
		case errors.Is(err, ErrScanInProgress):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, ErrInvalidScanPath):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, context.Canceled):
			writeError(w, http.StatusRequestTimeout, "scan cancelled")
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func (s *HTTPServer) Scan(ctx context.Context, requestedRoots []string) (*ScanResult, error) {
	if !s.scanMu.TryLock() {
		return nil, ErrScanInProgress
	}
	defer s.scanMu.Unlock()
	s.scanStatusMu.Lock()
	s.scanInProgress = true
	s.scanStatusMu.Unlock()
	defer func() {
		s.scanStatusMu.Lock()
		s.scanInProgress = false
		s.scanStatusMu.Unlock()
	}()

	if s.scanCtx != nil {
		if err := s.scanCtx.Err(); err != nil {
			return nil, err
		}
		scanCtx, cancel := context.WithCancel(ctx)
		stopCancel := context.AfterFunc(s.scanCtx, cancel)
		defer func() {
			stopCancel()
			cancel()
		}()
		ctx = scanCtx
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	roots := requestedRoots
	if len(roots) == 0 {
		roots = []string{s.cfg.Scanner.ScanRoot}
	}

	files := make([]scanner.DiscoveredFile, 0)
	seenRoots := make(map[string]struct{}, len(roots))
	seenFiles := make(map[string]struct{})
	resolvedRoots := make([]string, 0, len(roots))
	for _, requestedRoot := range roots {
		root, err := resolveScanPath(requestedRoot, s.cfg.Scanner.ScanRoot)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidScanPath, err)
		}
		if _, seen := seenRoots[root]; seen {
			continue
		}
		seenRoots[root] = struct{}{}
		resolvedRoots = append(resolvedRoots, root)

		scanCfg := s.cfg.Scanner
		scanCfg.ScanRoot = root
		rootFiles, err := scanner.New(
			scanCfg,
			s.cfg.Server.DataDir,
			s.cfg.Replicator.SnapshotDir,
		).ScanContext(ctx)
		if err != nil {
			return nil, fmt.Errorf("scan failed for %s: %w", root, err)
		}
		for _, file := range rootFiles {
			if _, seen := seenFiles[file.Path]; seen {
				continue
			}
			seenFiles[file.Path] = struct{}{}
			files = append(files, file)
		}
	}

	results := make([]ScanFileResult, 0, len(files))
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Check if this DB already exists to preserve its status
		existing, _ := s.catalog.GetDiscoveredByPath(f.Path)
		status := "discovered"
		if existing != nil && existing.Status != "discovered" {
			status = existing.Status
		}

		d := &catalog.DiscoveredDB{
			Name:          f.Name,
			SourcePath:    f.Path,
			SQLiteVersion: f.SQLiteVersion,
			PageSize:      f.PageSize,
			JournalMode:   f.JournalMode,
			SizeBytes:     f.SizeBytes,
			LastModified:  f.LastModified,
			GitHubRepo:    f.GitHubRepo,
			GitHubURL:     f.GitHubURL,
			Priority:      f.Priority,
			Status:        status,
		}
		var id int64
		var err error
		if existing != nil && discoveredMetadataMatches(existing, &f) {
			id = existing.ID
			d.Name = existing.Name
			err = s.catalog.UpdateAvailability(id, true)
		} else {
			id, err = s.catalog.UpsertDiscovered(d)
		}
		if err != nil {
			log.Printf("scan: failed to update %s: %v", f.Path, err)
			continue
		}
		results = append(results, ScanFileResult{
			ID:            id,
			Name:          d.Name,
			SourcePath:    f.Path,
			SizeBytes:     f.SizeBytes,
			SQLiteVersion: f.SQLiteVersion,
			Priority:      f.Priority,
			GitHubRepo:    f.GitHubRepo,
		})
	}

	discovered, err := s.catalog.ListDiscovered()
	if err != nil {
		return nil, fmt.Errorf("list discovered databases: %w", err)
	}
	for i := range discovered {
		db := &discovered[i]
		if !pathWithinAnyRoot(db.SourcePath, resolvedRoots) {
			continue
		}
		_, statErr := os.Stat(db.SourcePath)
		switch {
		case statErr == nil:
			if err := s.catalog.UpdateAvailability(db.ID, true); err != nil {
				log.Printf("scan: failed to confirm %s: %v", db.SourcePath, err)
			}
		case errors.Is(statErr, os.ErrNotExist):
			if err := s.catalog.UpdateAvailability(db.ID, false); err != nil {
				log.Printf("scan: failed to mark missing %s: %v", db.SourcePath, err)
			}
		default:
			log.Printf("scan: failed to check %s: %v", db.SourcePath, statErr)
		}
	}

	return &ScanResult{Scanned: len(results), Files: results}, nil
}

func discoveredMetadataMatches(existing *catalog.DiscoveredDB, file *scanner.DiscoveredFile) bool {
	return existing.SizeBytes == file.SizeBytes &&
		existing.LastModified.Format(time.RFC3339) == file.LastModified.Format(time.RFC3339) &&
		existing.SQLiteVersion == file.SQLiteVersion &&
		existing.PageSize == file.PageSize &&
		existing.JournalMode == file.JournalMode &&
		existing.GitHubRepo == file.GitHubRepo &&
		existing.GitHubURL == file.GitHubURL &&
		existing.Priority == file.Priority
}

func pathWithinAnyRoot(path string, roots []string) bool {
	cleanPath := filepath.Clean(path)
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
		if cleanPath == cleanRoot ||
			strings.HasPrefix(cleanPath, cleanRoot+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func resolveScanPath(path, configuredRoot string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("scan path cannot be empty")
	}

	configuredRoot = filepath.Clean(configuredRoot)
	switch {
	case path == "~" || path == "$HOME":
		path = configuredRoot
	case strings.HasPrefix(path, "~/"):
		path = filepath.Join(configuredRoot, strings.TrimPrefix(path, "~/"))
	case strings.HasPrefix(path, "$HOME/"):
		path = filepath.Join(configuredRoot, strings.TrimPrefix(path, "$HOME/"))
	}

	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("scan path must be absolute: %s", path)
	}
	path = filepath.Clean(path)
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("scan path is not accessible: %s: %v", path, err)
	}
	if _, err := os.Stat(resolvedPath); err != nil {
		return "", fmt.Errorf("scan path is not accessible: %s: %v", resolvedPath, err)
	}
	return resolvedPath, nil
}

func (s *HTTPServer) handleDiscovered(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	dbs, err := s.catalog.ListDiscovered()
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to list discovered: %v", err))
		return
	}

	var result []map[string]interface{}
	for _, d := range dbs {
		result = append(result, s.discoveredJSON(&d))
	}
	if result == nil {
		result = []map[string]interface{}{}
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *HTTPServer) handleDiscoveredItem(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/discovered/")
	parts := strings.SplitN(path, "/", 2)

	if parts[0] == "" {
		writeError(w, http.StatusBadRequest, "database id required")
		return
	}

	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid database id")
		return
	}

	if len(parts) == 1 || parts[1] == "" {
		s.handleDiscoveredGet(w, r, id)
		return
	}

	resourceParts := strings.SplitN(parts[1], "/", 2)
	if len(resourceParts) > 1 && resourceParts[1] != "" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	switch resourceParts[0] {
	case "replicate", "restore", "snapshots", "versions", "transitions":
		if s.rejectProtectedOperation(w, r, id) {
			return
		}
	}
	switch resourceParts[0] {
	case "replicate":
		s.handleReplicate(w, r, id)
	case "restore":
		s.handleRestore(w, r, id)
	case "snapshots":
		s.handleSnapshots(w, r, id)
	case "versions":
		s.handleSchemaVersions(w, r, id)
	case "transitions":
		s.handleSchemaTransitions(w, r, id)
	case "schema":
		s.handleDiscoveredSchema(w, r, id)
	case "table":
		s.handleDiscoveredTable(w, r, id)
	case "query":
		s.handleDiscoveredQuery(w, r, id)
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

func (s *HTTPServer) openDiscoveredReadOnly(ctx context.Context, id int64) (*catalog.DiscoveredDB, *sql.DB, error) {
	discovered, err := s.catalog.GetDiscovered(id)
	if err != nil {
		return nil, nil, err
	}
	if discovered.Inspection != nil {
		db, err := s.openEtcqliteProjection(ctx, discovered)
		return discovered, db, err
	}
	info, err := os.Stat(discovered.SourcePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			_ = s.catalog.UpdateAvailability(id, false)
			return nil, nil, fmt.Errorf("database file is no longer available")
		}
		return nil, nil, fmt.Errorf("check database file: %w", err)
	}
	if info.IsDir() {
		return nil, nil, fmt.Errorf("database path is a directory")
	}
	db, err := replicator.OpenReadOnly(discovered.SourcePath)
	if err != nil {
		return nil, nil, fmt.Errorf("open database read-only: %w", err)
	}
	return discovered, db, nil
}

func writeDiscoveredOpenError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "database not found")
		return
	}
	if errors.Is(err, etcqlite.ErrProtected) {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	writeError(w, http.StatusConflict, err.Error())
}

func (s *HTTPServer) handleDiscoveredSchema(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), discoveredQueryTimeout)
	defer cancel()
	_, db, err := s.openDiscoveredReadOnly(ctx, id)
	if err != nil {
		writeDiscoveredOpenError(w, err)
		return
	}
	defer db.Close()

	tables, err := service.GetDatabaseSchema(ctx, db)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, tables)
}

func (s *HTTPServer) handleDiscoveredTable(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tableName := r.URL.Query().Get("name")
	if tableName == "" {
		writeError(w, http.StatusBadRequest, "table name required")
		return
	}
	limit := boundedQueryInt(r.URL.Query().Get("limit"), 100, 1, 500)
	offset := boundedQueryInt(r.URL.Query().Get("offset"), 0, 0, 1_000_000_000)

	ctx, cancel := context.WithTimeout(r.Context(), discoveredQueryTimeout)
	defer cancel()
	discovered, db, err := s.openDiscoveredReadOnly(ctx, id)
	if err != nil {
		writeDiscoveredOpenError(w, err)
		return
	}
	defer db.Close()

	var exists int
	if err := db.QueryRowContext(
		ctx,
		"SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?",
		tableName,
	).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "table not found")
			return
		}
		writeError(w, http.StatusBadRequest, fmt.Sprintf("check table: %v", err))
		return
	}

	statement := fmt.Sprintf(
		"SELECT * FROM %s LIMIT %d OFFSET %d",
		quoteSQLiteIdentifier(tableName),
		limit,
		offset,
	)
	query := service.QueryDatabase
	if discovered.Inspection != nil {
		query = service.QueryProjection
	}
	result, err := query(ctx, db, statement, nil, limit, 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *HTTPServer) handleDiscoveredQuery(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		SQL    string   `json:"sql"`
		Params []string `json:"params,omitempty"`
		Limit  int      `json:"limit,omitempty"`
		Offset int      `json:"offset,omitempty"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid query request: %v", err))
		return
	}
	if err := validateReadOnlyQuery(req.SQL); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Limit = boundedInt(req.Limit, 1000, 1, 1000)
	req.Offset = boundedInt(req.Offset, 0, 0, 1_000_000_000)

	ctx, cancel := context.WithTimeout(r.Context(), discoveredQueryTimeout)
	defer cancel()
	discovered, db, err := s.openDiscoveredReadOnly(ctx, id)
	if err != nil {
		writeDiscoveredOpenError(w, err)
		return
	}
	defer db.Close()

	query := service.QueryDatabase
	if discovered.Inspection != nil {
		query = service.QueryProjection
	}
	result, err := query(ctx, db, req.SQL, req.Params, req.Limit, req.Offset)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func boundedQueryInt(value string, fallback, minimum, maximum int) int {
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return boundedInt(parsed, fallback, minimum, maximum)
}

func boundedInt(value, fallback, minimum, maximum int) int {
	if value == 0 {
		return fallback
	}
	if value < minimum {
		return minimum
	}
	if value > maximum {
		return maximum
	}
	return value
}

func quoteSQLiteIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}

func validateReadOnlyQuery(statement string) error {
	trimmed, err := trimLeadingSQLTrivia(statement)
	if err != nil {
		return err
	}
	if trimmed == "" {
		return fmt.Errorf("query is required")
	}
	if terminator := sqlStatementTerminator(trimmed); terminator >= 0 {
		trailing, err := trimLeadingSQLTrivia(trimmed[terminator+1:])
		if err != nil {
			return err
		}
		if trailing != "" {
			return fmt.Errorf("only one SELECT statement is allowed")
		}
		trimmed = strings.TrimSpace(trimmed[:terminator])
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return fmt.Errorf("query is required")
	}
	switch strings.ToUpper(fields[0]) {
	case "SELECT", "WITH":
		return nil
	default:
		return fmt.Errorf("only SELECT queries are allowed")
	}
}

func trimLeadingSQLTrivia(statement string) (string, error) {
	remaining := strings.TrimSpace(statement)
	for {
		switch {
		case strings.HasPrefix(remaining, "--"):
			if newline := strings.IndexByte(remaining, '\n'); newline >= 0 {
				remaining = strings.TrimSpace(remaining[newline+1:])
				continue
			}
			return "", nil
		case strings.HasPrefix(remaining, "/*"):
			end := strings.Index(remaining[2:], "*/")
			if end < 0 {
				return "", fmt.Errorf("unterminated SQL comment")
			}
			remaining = strings.TrimSpace(remaining[end+4:])
			continue
		default:
			return remaining, nil
		}
	}
}

func sqlStatementTerminator(statement string) int {
	var quote byte
	lineComment := false
	blockComment := false
	for i := 0; i < len(statement); i++ {
		current := statement[i]
		next := byte(0)
		if i+1 < len(statement) {
			next = statement[i+1]
		}
		if lineComment {
			if current == '\n' {
				lineComment = false
			}
			continue
		}
		if blockComment {
			if current == '*' && next == '/' {
				blockComment = false
				i++
			}
			continue
		}
		if quote != 0 {
			if quote == '[' {
				if current == ']' {
					quote = 0
				}
				continue
			}
			if current == quote {
				if next == quote {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch {
		case current == '-' && next == '-':
			lineComment = true
			i++
		case current == '/' && next == '*':
			blockComment = true
			i++
		case current == '\'', current == '"', current == '`', current == '[':
			quote = current
		case current == ';':
			return i
		}
	}
	return -1
}

func (s *HTTPServer) handleDiscoveredGet(w http.ResponseWriter, r *http.Request, id int64) {
	switch r.Method {
	case http.MethodGet:
		d, err := s.catalog.GetDiscovered(id)
		if err != nil {
			writeError(w, http.StatusNotFound, "database not found")
			return
		}

		result := s.discoveredJSON(d)

		// Include replication state if available
		rs, err := s.catalog.GetReplicationState(id)
		if err == nil {
			result["replication"] = map[string]interface{}{
				"replica_name":     rs.ReplicaName,
				"last_frame":       rs.LastFrame,
				"page_size":        rs.PageSize,
				"last_sync":        rs.LastSync,
				"sync_mode":        rs.SyncMode,
				"base_snapshot_id": rs.BaseSnapshotID.Int64,
			}
		}

		writeJSON(w, http.StatusOK, result)

	case http.MethodDelete:
		d, err := s.catalog.GetDiscovered(id)
		if err != nil {
			writeDiscoveredOpenError(w, err)
			return
		}
		if d.Inspection != nil {
			s.inspectionMu.Lock()
			defer s.inspectionMu.Unlock()
			d, err = s.catalog.GetDiscovered(id)
			if err != nil {
				writeDiscoveredOpenError(w, err)
				return
			}
			s.sensitiveConsent.Delete(id)
			if err := s.removeProjection(d.SourcePath); err != nil {
				writeInspectionError(w, err)
				return
			}
		}
		if err := s.catalog.DeleteDiscovered(id); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})

	case http.MethodPatch:
		var req struct {
			Favorite *bool `json:"favorite"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
			return
		}
		if req.Favorite == nil {
			writeError(w, http.StatusBadRequest, "favorite is required")
			return
		}
		if err := s.catalog.UpdateFavorite(id, *req.Favorite); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "database not found")
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{
			"success":  true,
			"favorite": *req.Favorite,
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleReplicate(w http.ResponseWriter, r *http.Request, id int64) {
	switch r.Method {
	case http.MethodPost:
		s.handleStartReplication(w, r, id)
	case http.MethodDelete:
		s.handleStopReplication(w, r, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleStartReplication(w http.ResponseWriter, _ *http.Request, id int64) {
	d, err := s.catalog.GetDiscovered(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "database not found")
		return
	}
	if replicator.IsManagedReplica(d.SourcePath, s.cfg.Replicator.ReplicaDir) {
		writeError(w, http.StatusConflict, "cannot replicate a managed replica")
		return
	}

	replicaPath := filepath.Join(s.cfg.Replicator.ReplicaDir, d.Name+".sqlite")
	state, stateErr := s.catalog.GetReplicationState(id)
	switch {
	case stateErr == nil:
		if _, err := os.Stat(replicaPath); err == nil {
			changedTables, err := replicator.DifferentialSync(d.SourcePath, replicaPath)
			if err != nil {
				if statusErr := s.catalog.UpdateStatus(id, "error", err.Error()); statusErr != nil {
					log.Printf("replication: failed to record resume error for %d: %v", id, statusErr)
				}
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("resume sync failed: %v", err))
				return
			}
			state.LastSync = time.Now()
			state.SyncMode = "differential"
			if err := s.catalog.SetReplicationState(state); err != nil {
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to update replication state: %v", err))
				return
			}
			if err := s.catalog.UpdateStatus(id, "replicating", ""); err != nil {
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to update status: %v", err))
				return
			}
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"status":         "replicating",
				"replica_path":   replicaPath,
				"sync_mode":      "differential",
				"changed_tables": changedTables,
			})
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to inspect replica: %v", err))
			return
		}
	case errors.Is(stateErr, sql.ErrNoRows):
	default:
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to load replication state: %v", stateErr))
		return
	}

	// Create snapshot directory for this DB
	snapshotDir := filepath.Join(s.cfg.Replicator.SnapshotDir, d.Name)
	if err := os.MkdirAll(snapshotDir, 0755); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to create snapshot dir: %v", err))
		return
	}

	// Perform initial sync (creates replica via VACUUM INTO)
	_, err = replicator.InitialSync(d.SourcePath, replicaPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("initial sync failed: %v", err))
		return
	}

	snapshotVersion, err := s.catalog.NextSnapshotVersion(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to choose snapshot version: %v", err))
		return
	}

	// Create a snapshot from the replica for consistency
	snapshotPath := filepath.Join(snapshotDir, fmt.Sprintf("v%d.sqlite", snapshotVersion))
	snapshotSize, err := replicator.CreateSnapshot(replicaPath, snapshotPath)
	if err != nil {
		// Clean up replica on failure
		os.Remove(replicaPath)
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("snapshot creation failed: %v", err))
		return
	}

	// Extract schema from the replica for consistency
	replicaDB, err := replicator.OpenReadOnly(replicaPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to open replica for schema: %v", err))
		return
	}
	schemaSQL, err := schema.ExtractSchema(replicaDB)
	replicaDB.Close()
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("schema extraction failed: %v", err))
		return
	}

	normalizedSchema := schema.NormalizeSchema(schemaSQL)
	schemaHash := schema.HashSchema(normalizedSchema)

	schemaVersion := 0
	latestSchema, err := s.catalog.LatestSchemaVersion(id)
	switch {
	case err == nil:
		schemaVersion = latestSchema.Version
		if latestSchema.SchemaHash != schemaHash {
			schemaVersion++
			if _, err := s.catalog.InsertSchemaVersion(&catalog.SchemaVersion{
				DatabaseID: id,
				Version:    schemaVersion,
				SchemaSQL:  schemaSQL,
				SchemaHash: schemaHash,
			}); err != nil {
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to store schema: %v", err))
				return
			}
		}
	case errors.Is(err, sql.ErrNoRows):
		if _, err := s.catalog.InsertSchemaVersion(&catalog.SchemaVersion{
			DatabaseID: id,
			Version:    schemaVersion,
			SchemaSQL:  schemaSQL,
			SchemaHash: schemaHash,
		}); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to store schema: %v", err))
			return
		}
	default:
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to load schema history: %v", err))
		return
	}

	trigger := "manual"
	if snapshotVersion == 1 {
		trigger = "initial"
	}
	snapID, err := s.catalog.InsertSnapshot(&catalog.Snapshot{
		DatabaseID:    id,
		Version:       snapshotVersion,
		SchemaVersion: schemaVersion,
		SnapshotPath:  snapshotPath,
		SizeBytes:     snapshotSize,
		Trigger:       trigger,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to record snapshot: %v", err))
		return
	}

	// Set replication state
	err = s.catalog.SetReplicationState(&catalog.ReplicationState{
		DatabaseID:     id,
		ReplicaName:    d.Name,
		BaseSnapshotID: sql.NullInt64{Int64: snapID, Valid: true},
		LastSync:       time.Now(),
		SyncMode:       "full",
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to set replication state: %v", err))
		return
	}

	// Update status to replicating
	if err := s.catalog.UpdateStatus(id, "replicating", ""); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to update status: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":       "replicating",
		"replica_path": replicaPath,
		"snapshot_id":  snapID,
		"schema_hash":  schemaHash,
	})
}

func (s *HTTPServer) handleStopReplication(w http.ResponseWriter, _ *http.Request, id int64) {
	_, err := s.catalog.GetDiscovered(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "database not found")
		return
	}

	if err := s.catalog.UpdateStatus(id, "paused", ""); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to update status: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "paused",
	})
}

func (s *HTTPServer) handleRestore(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	d, err := s.catalog.GetDiscovered(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "database not found")
		return
	}

	// Parse optional version from request body
	var req struct {
		Version *int `json:"version"`
	}
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&req)
	}

	snapshots, err := s.catalog.ListSnapshots(id)
	if err != nil || len(snapshots) == 0 {
		writeError(w, http.StatusNotFound, "no snapshots available")
		return
	}

	// Find the right snapshot
	var target *catalog.Snapshot
	if req.Version != nil {
		for i := range snapshots {
			if snapshots[i].Version == *req.Version {
				target = &snapshots[i]
				break
			}
		}
		if target == nil {
			writeError(w, http.StatusNotFound, fmt.Sprintf("snapshot version %d not found", *req.Version))
			return
		}
	} else {
		// Use latest (list is ordered DESC by version)
		target = &snapshots[0]
	}

	replicaPath := filepath.Join(s.cfg.Replicator.ReplicaDir, d.Name+".sqlite")
	if err := replicator.RestoreSnapshot(target.SnapshotPath, replicaPath); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("restore failed: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"restored_version": target.Version,
		"snapshot_path":    target.SnapshotPath,
		"replica_path":     replicaPath,
	})
}

func (s *HTTPServer) handleSnapshots(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	snaps, err := s.catalog.ListSnapshots(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to list snapshots: %v", err))
		return
	}

	var result []map[string]interface{}
	for _, snap := range snaps {
		result = append(result, map[string]interface{}{
			"id":             snap.ID,
			"version":        snap.Version,
			"schema_version": snap.SchemaVersion,
			"snapshot_path":  snap.SnapshotPath,
			"created_at":     snap.CreatedAt,
			"size_bytes":     snap.SizeBytes,
			"trigger":        snap.Trigger,
		})
	}
	if result == nil {
		result = []map[string]interface{}{}
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *HTTPServer) handleSchemaVersions(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	versions, err := s.catalog.ListSchemaVersions(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to list schema versions: %v", err))
		return
	}

	var result []map[string]interface{}
	for _, v := range versions {
		result = append(result, map[string]interface{}{
			"id":          v.ID,
			"version":     v.Version,
			"schema_sql":  v.SchemaSQL,
			"schema_hash": v.SchemaHash,
			"detected_at": v.DetectedAt,
		})
	}
	if result == nil {
		result = []map[string]interface{}{}
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *HTTPServer) handleSchemaTransitions(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	transitions, err := s.catalog.ListTransitions(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to list transitions: %v", err))
		return
	}

	var result []map[string]interface{}
	for _, t := range transitions {
		result = append(result, map[string]interface{}{
			"id":           t.ID,
			"from_version": t.FromVersion,
			"to_version":   t.ToVersion,
			"detected_ddl": t.DetectedDDL,
			"summary":      t.Summary,
			"detected_at":  t.DetectedAt,
		})
	}
	if result == nil {
		result = []map[string]interface{}{}
	}
	writeJSON(w, http.StatusOK, result)
}

func discoveredToJSON(d *catalog.DiscoveredDB, replicaDir string) map[string]interface{} {
	return map[string]interface{}{
		"id":             d.ID,
		"name":           d.Name,
		"source_path":    d.SourcePath,
		"status":         d.Status,
		"priority":       d.Priority,
		"sqlite_version": d.SQLiteVersion,
		"page_size":      d.PageSize,
		"journal_mode":   d.JournalMode,
		"size_bytes":     d.SizeBytes,
		"last_modified":  d.LastModified,
		"first_seen":     d.FirstSeen,
		"last_scanned":   d.LastScanned,
		"github_repo":    d.GitHubRepo,
		"github_url":     d.GitHubURL,
		"error_message":  d.ErrorMessage,
		"favorite":       d.Favorite,
		"available":      d.Available,
		"is_replica":     replicator.IsManagedReplica(d.SourcePath, replicaDir),
	}
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
