// Package host serves local Thread commands through an owner-only Unix socket.
package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/buildinfo"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	routineexec "github.com/douglasjarquin/sum/apps/sum/internal/routines"
	"github.com/douglasjarquin/sum/apps/sum/internal/runlock"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"golang.org/x/sys/unix"
)

type publicationLock struct {
	mu   sync.Mutex
	refs int
}

type Host struct {
	store                    *store.Store
	lock                     *os.File
	transitionLock           *os.File
	listener                 net.Listener
	mu                       sync.Mutex
	scopeMu                  sync.RWMutex
	delegationMu             sync.Mutex
	worktreeMu               sync.Mutex
	publicationMu            sync.Mutex
	publications             map[int64]*publicationLock
	closing                  bool
	stopAck                  chan struct{}
	active                   map[net.Conn]struct{}
	clients                  sync.WaitGroup
	closeOnce                sync.Once
	closeErr                 error
	backend                  engine.Backend
	workerCtx                context.Context
	workerCancel             context.CancelFunc
	shutdownCtx              context.Context
	shutdownCancel           context.CancelFunc
	worker                   sync.WaitGroup
	wake                     chan struct{}
	activeMu                 sync.Mutex
	activeID                 int64
	activeCancel             context.CancelFunc
	launcher                 WorkerLauncher
	routes                   route.Invoker
	helperCheckout           string
	runtimeDir               string
	startedAt                time.Time
	judgePin                 string
	judgeHooks               []string
	judgmentGrants           string
	accountEvidence          []string
	remainderBin             string
	selectBounds             selectTiming
	launchAuthority          launchAuthorityVerifier
	inflight                 map[int64]struct{}
	nowMu                    sync.RWMutex
	backendMu                sync.RWMutex
	now                      func() time.Time
	gateway                  *connections.Gateway
	routineService           *routineexec.Service
	routineStarted           bool
	oauth                    *auth.Manager
	custody                  auth.Custody
	screenPause              time.Duration
	screenBudget             time.Duration
	attachReadbackTimeout    time.Duration
	controlTimeout           time.Duration
	afterLaunchRecordForTest func()
	// afterSelectionSaveForTest runs after a select's outcome is committed
	// and before it is read back.
	afterSelectionSaveForTest func(context.Context)
}

func Open(dir string) (*Host, error) {
	return openWithClock(dir, nil)
}

// newDatabaseSeedForTest is nil in production. The package tests set it once to
// the bytes of a database that store.Open already migrated, and openWithClock
// writes it into a database file it has just created. Each disposable test
// runtime then starts from that one migration instead of repeating it.
var newDatabaseSeedForTest []byte

func openWithClock(dir string, clock func() time.Time) (*Host, error) {
	transitionLock, err := runlock.Acquire(dir, false)
	if err != nil {
		if errors.Is(err, runlock.ErrContended) {
			return nil, errors.New("host cannot start while a runtime restore is replacing the runtime directory")
		}
		return nil, err
	}
	releaseTransition := func() {
		_ = runlock.Release(transitionLock)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		releaseTransition()
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		releaseTransition()
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0700 || stat.Uid != uint32(os.Getuid()) {
		releaseTransition()
		return nil, errors.New("runtime directory must be owned by the current user and have mode 0700")
	}
	lockFD, err := unix.Open(filepath.Join(dir, "host.lock"), unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		releaseTransition()
		return nil, err
	}
	lock := os.NewFile(uintptr(lockFD), "host.lock")
	lockInfo, err := lock.Stat()
	if err != nil {
		lock.Close()
		releaseTransition()
		return nil, err
	}
	lockOwner, ok := lockInfo.Sys().(*syscall.Stat_t)
	if !ok || !lockInfo.Mode().IsRegular() || lockInfo.Mode().Perm()&0077 != 0 || lockOwner.Uid != uint32(os.Getuid()) {
		lock.Close()
		releaseTransition()
		return nil, errors.New("host lock must be an owner-only regular file")
	}
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		releaseTransition()
		return nil, fmt.Errorf("host lock: %w", err)
	}
	fail := func(e error) (*Host, error) {
		unix.Flock(int(lock.Fd()), unix.LOCK_UN)
		lock.Close()
		releaseTransition()
		return nil, e
	}
	socket := filepath.Join(dir, "host.sock")
	if len([]byte(socket)) >= 104 {
		return fail(errors.New("runtime path is too long for a Unix socket"))
	}
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fail(errors.New("socket path is not a socket"))
		}
		conn, e := net.Dial("unix", socket)
		if e == nil {
			conn.Close()
			return fail(errors.New("socket is active"))
		}
		if !errors.Is(e, unix.ECONNREFUSED) {
			return fail(fmt.Errorf("check stale socket: %w", e))
		}
		if err = os.Remove(socket); err != nil {
			return fail(err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	databasePath := filepath.Join(dir, "state.sqlite")
	info, err = os.Lstat(databasePath)
	if errors.Is(err, os.ErrNotExist) {
		file, e := os.OpenFile(databasePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if e != nil {
			return fail(e)
		}
		if len(newDatabaseSeedForTest) > 0 {
			if _, e = file.Write(newDatabaseSeedForTest); e != nil {
				file.Close()
				return fail(e)
			}
		}
		if e = file.Close(); e != nil {
			return fail(e)
		}
		info, err = os.Lstat(databasePath)
	}
	if err != nil {
		return fail(err)
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || owner.Uid != uint32(os.Getuid()) {
		return fail(errors.New("database must be an owner-only regular file"))
	}
	database, err := store.Open(databasePath)
	if err != nil {
		return fail(err)
	}
	if err = database.MarkInterrupted(context.Background()); err != nil {
		database.Close()
		return fail(err)
	}
	revalidateNow := time.Now
	if clock != nil {
		revalidateNow = clock
	}
	if err = database.RevalidateProviderQuestions(context.Background(), revalidateNow().UnixMilli()); err != nil {
		database.Close()
		return fail(err)
	}
	if err = database.RevalidateActionIntents(context.Background(), revalidateNow().UnixMilli()); err != nil {
		database.Close()
		return fail(err)
	}
	custody, err := auth.OpenFileCustody(filepath.Join(dir, "custody"))
	if err != nil {
		database.Close()
		return fail(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		database.Close()
		return fail(err)
	}
	if err = os.Chmod(socket, 0600); err != nil {
		listener.Close()
		database.Close()
		return fail(err)
	}
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	oauth := auth.NewManager(database, custody, nil, nil)
	if err = oauth.SweepExpiredAttempts(context.Background()); err != nil {
		shutdownCancel()
		_ = oauth.Close()
		database.Close()
		listener.Close()
		return fail(err)
	}
	// Before any request or renewal can use one, a hosted MCP credential from
	// before discovery is retired, so it is never sent again.
	if err = oauth.RetirePreDiscoveryCredentials(context.Background()); err != nil {
		shutdownCancel()
		_ = oauth.Close()
		database.Close()
		listener.Close()
		return fail(err)
	}
	var host *Host
	gateway := connections.NewGateway(database, custody, connections.DefaultAdapters(nil), func() time.Time {
		if host == nil {
			return time.Now()
		}
		return host.currentTime()
	})
	host = &Host{store: database, lock: lock, transitionLock: transitionLock, listener: listener, active: make(map[net.Conn]struct{}), inflight: map[int64]struct{}{}, publications: map[int64]*publicationLock{}, wake: make(chan struct{}, 1), runtimeDir: dir, startedAt: time.Now(), shutdownCtx: shutdownCtx, shutdownCancel: shutdownCancel, custody: custody, oauth: oauth, gateway: gateway, now: clock}
	host.configureRoutineService()
	host.worker.Add(1)
	go host.credentialRenewalLoop()
	host.worker.Add(1)
	go host.settlementRecoveryLoop()
	host.SetHelper(os.Getenv("SUM_HELPER_CHECKOUT"), os.Getenv("SUM_JUDGE_PIN"), os.Getenv("SUM_JUDGE_HOOKS"))
	host.SetJudgmentGrants(os.Getenv("SUM_JUDGMENT_GRANTS"))
	host.SetAccountEvidence(os.Getenv("SUM_ACCOUNT_EVIDENCE"))
	host.SetRemainder(os.Getenv("SUM_REMAINDER_BIN"))
	host.launchAuthority = productionLaunchAuthority{host: host}
	return host, nil
}

func defaultMemoryScope(scope string) string {
	if scope == "" {
		return "space"
	}
	return scope
}

func emptyProtocolResponse(engineConfigured bool) protocol.Response {
	return protocol.Response{
		Version:           protocol.Version,
		EngineConfigured:  engineConfigured,
		Memories:          []store.Memory{},
		ServedSources:     []store.ServedSource{},
		Views:             []store.View{},
		Results:           []store.Result{},
		Spaces:            []string{},
		SkillSources:      []store.SkillSource{},
		Projects:          []store.Project{},
		Connections:       []store.Connection{},
		ConnectionGrants:  []store.ConnectionGrant{},
		ProviderQuestions: []store.ProviderQuestion{},
		RoutinePreview:    []store.RoutineFirePreview{},
		RoutineViews:      []store.RoutineView{},
		PausedRoutines:    []store.Routine{},
	}
}

func (h *Host) Serve() error {
	h.startRoutineService()
	for {
		conn, err := h.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				h.mu.Lock()
				ack := h.stopAck
				h.mu.Unlock()
				if ack != nil {
					<-ack
				}
				return nil
			}
			return err
		}
		peer, ok := conn.(*net.UnixConn)
		if !ok || !ownerPeer(peer) {
			conn.Close()
			continue
		}
		h.mu.Lock()
		if h.closing {
			h.mu.Unlock()
			conn.Close()
			continue
		}
		h.clients.Add(1)
		h.active[conn] = struct{}{}
		h.mu.Unlock()
		go func() {
			defer h.clients.Done()
			defer func() {
				conn.Close()
				h.mu.Lock()
				delete(h.active, conn)
				h.mu.Unlock()
			}()
			h.serveClient(conn)
		}()
	}
}

func (h *Host) serveClient(conn net.Conn) {
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), 8*1024*1024)
	out := json.NewEncoder(conn)
	for scanner.Scan() {
		stop := false
		var req protocol.Request
		response := emptyProtocolResponse(h.getBackend() != nil)
		response.HostPID = os.Getpid()
		response.HostStartedAt = h.startedAt.UnixMilli()
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			response.Error = "invalid request"
		} else if req.Version != protocol.Version {
			response.Error = "unsupported protocol version"
		} else if req.DelegationID != "" {
			// The delegation binding is private to the host's internal
			// delegation path. A client must never assign delegation
			// provenance to its own launches: reusing a visible key would
			// hijack already_delegated replay recovery.
			response.Error = "delegation binding is internal and not accepted from client requests"
		} else {
			switch req.Command {
			case "status":
				report := &protocol.RouteInterpreter{HelperCheckout: h.helperCheckout != ""}
				if report.HelperCheckout {
					if python, err := route.ResolvePython(); err != nil {
						report.Error = err.Error()
					} else {
						report.Path = python
					}
				}
				response.RouteInterpreter = report
				response.HostBuild = buildinfo.String()
				if executable, err := os.Executable(); err == nil {
					if executable, err = filepath.EvalSymlinks(executable); err == nil {
						response.HostExecutable = executable
					}
				}
			case "list-spaces":
				spaces, err := h.store.Spaces(context.Background())
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Spaces = spaces
				}
			case "stop":
				stop = true
			case "send":
				receipt, err := h.store.Send(context.Background(), req.Space, req.RequestID, req.Text)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Receipt = &receipt
					h.wakeWorker()
				}
			case "save-project":
				h.scopeMu.Lock()
				_, err := h.store.SaveProject(context.Background(), req.Space, req.RequestID, req.Name, req.Root, req.TargetRevision)
				if err != nil {
					response.Error = err.Error()
				}
				h.scopeMu.Unlock()
			case "list-projects":
				projects, err := h.store.Projects(context.Background(), req.Space)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Projects = projects
				}
			case "save-skill-source":
				h.scopeMu.Lock()
				_, err := h.store.SaveScopedSkillSource(context.Background(), req.Space, req.RequestID, req.Name, req.Root, req.RelativePath, req.Scope, req.TargetRevision)
				if err != nil {
					response.Error = err.Error()
				}
				h.scopeMu.Unlock()
			case "list-skills":
				sources, err := h.store.SkillSources(context.Background(), req.Space)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.SkillSources = sources
				}
			case "list-skill-sources":
				sources, err := h.store.SkillSourcesForProject(context.Background(), req.Space, req.ProjectRoot)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.SkillSources = sources
				}
			case "edit-skill":
				h.scopeMu.Lock()
				expected := req.ExpectedRevision
				if expected == 0 {
					expected = req.TargetRevision
				}
				expectedVersion := req.ExpectedVersion
				if expectedVersion == "" {
					expectedVersion = req.ContentVersion
				}
				source, err := h.store.EditSkillSource(context.Background(), req.Space, req.RequestID, req.Name, req.Root, req.Text, expectedVersion, expected, "local-user", "host-command", time.Now().UnixMilli(), func(current store.SkillSource) (store.SkillWriteResult, error) {
					return writeSkillAtomically(current, req.Text, expectedVersion)
				})
				if err != nil {
					response.Error = err.Error()
				} else {
					response.SkillSources = []store.SkillSource{source}
				}
				h.scopeMu.Unlock()
			case "read-skill":
				h.scopeMu.RLock()
				sources, err := h.store.SkillSources(context.Background(), req.Space)
				if err != nil {
					response.Error = err.Error()
				} else {
					found := false
					for _, source := range sources {
						if source.Name == req.Name {
							found = true
							skill, e := readSkill(source)
							if e != nil {
								response.Error = e.Error()
							} else {
								response.Skill = &skill
							}
							break
						}
					}
					if !found {
						response.Error = "Skill source not found"
					}
				}
				h.scopeMu.RUnlock()
			case "cancel-attempt":
				state, err := h.store.CancelAttempt(context.Background(), req.Space, req.RequestID, req.AttemptID)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.AttemptState = state
					if state == "cancel_requested" {
						h.cancelBackend(req.AttemptID)
					}
				}
			case "continue-attempt":
				id, err := h.store.ContinueAttempt(context.Background(), req.Space, req.RequestID, req.AttemptID)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.AttemptID = id
					h.wakeWorker()
				}
			case "list-memory-sources":
				memories, err := h.store.MemorySources(context.Background(), req.Space, req.ProjectRoot)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Memories = memories
				}
			case "inspect-memory":
				memory, err := h.store.InspectMemory(context.Background(), req.Space, req.Name, defaultMemoryScope(req.Scope), req.ProjectRoot)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Memory = &memory
				}
			case "edit-memory":
				expected := req.ExpectedRevision
				if expected == 0 {
					expected = req.TargetRevision
				}
				memory, err := h.store.EditMemory(context.Background(), req.Space, req.RequestID, req.Name, req.Text, defaultMemoryScope(req.Scope), req.ProjectRoot, expected, "local-user", "host-command", time.Now().UnixMilli())
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Memory = &memory
				}
			case "inspect-served-sources":
				sources, err := h.store.ServedSources(context.Background(), req.Space, req.AttemptID, req.TaskID, req.WorkIntentID)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.ServedSources = sources
				}
			case "retrieve-served-sources":
				sources, err := h.store.RetrieveWorkerServedSources(context.Background(), req.Space, req.TaskID, req.WorkIntentID, req.HandoffRef, h.currentTime().UnixMilli())
				if err != nil {
					response.Error = err.Error()
				} else {
					response.ServedSources = sources
				}
			case "propose-memory":
				decision, err := h.store.ProposeMemory(context.Background(), req.Space, req.RequestID, req.Name, req.Text, req.TargetRevision)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Decision = &decision
				}
			case "reject-memory":
				err := h.store.RejectMemory(context.Background(), req.Space, req.DecisionID, req.DecisionRevision, req.TargetRevision, true)
				if err != nil {
					response.Error = err.Error()
				}
			case "accept-memory":
				err := h.store.AcceptMemory(context.Background(), req.Space, req.DecisionID, req.DecisionRevision, req.TargetRevision, true)
				if err != nil {
					response.Error = err.Error()
				}
			case "add-result":
				var result store.Result
				var err error
				if req.ResultInput != nil {
					// The host boundary fails closed on unbound worker reports
					// before the store does: an empty evidence class normalizes
					// to worker_report, so both spellings are enforced here.
					class := req.ResultInput.EvidenceClass
					if class == "" {
						class = "worker_report"
					}
					if class == "worker_report" && (req.ResultInput.TaskID <= 0 || req.ResultInput.WorkIntentID <= 0) {
						err = errors.New("worker_report results require a positive task_id and work_intent_id; independent evidence must use an explicit non-worker evidence class")
					} else {
						result, err = h.store.AddRichResult(context.Background(), req.Space, req.RequestID, *req.ResultInput)
					}
				} else {
					result, err = h.store.AddResult(context.Background(), req.Space, req.RequestID, req.Kind, req.Text, req.Origin, req.ArtifactHost, req.ArtifactPath)
				}
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Result = &result
				}
			case "list-results":
				results, err := h.store.ListResults(context.Background(), req.Space)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Results = results
				}
			case "inspect-result", "export-result":
				inspection, err := h.inspectResult(context.Background(), req.Space, req.ResultID)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Result = &inspection.Result
					response.ResultInspection = &inspection
					if req.Command == "export-result" {
						exported := exportResult(inspection)
						response.ResultExport = &exported
					}
				}
			case "save-view":
				view, err := h.store.SaveView(context.Background(), req.Space, req.RequestID, req.Name, req.Kind, req.TargetRevision)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.View = &view
				}
			case "list-views":
				views, err := h.store.ListViews(context.Background(), req.Space)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Views = views
				}
			case "inspect-view":
				view, err := h.store.InspectView(context.Background(), req.Space, req.Name)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.View = &view
				}
			case "save-custom-view":
				expected := req.ExpectedRevision
				if expected == 0 {
					expected = req.TargetRevision
				}
				view, err := h.store.SaveCustomView(context.Background(), req.Space, req.RequestID, req.Name, req.ViewSpec, expected, "local-user", time.Now().UnixMilli())
				if err != nil {
					response.Error = err.Error()
				} else {
					response.View = &view
				}
			case "invoke-view-action":
				actionResponse := h.invokeViewAction(context.Background(), req)
				actionResponse.EngineConfigured = response.EngineConfigured
				response = actionResponse
			case "evaluate-view", "query-view":
				evaluation, err := h.store.EvaluateView(context.Background(), req.Space, req.Name, h.currentTime().UnixMilli())
				if err != nil {
					response.Error = err.Error()
				} else {
					response.ViewEvaluation = &evaluation
					response.View = &evaluation.View
				}
			case "open-view":
				view, results, err := h.store.OpenView(context.Background(), req.Space, req.Name)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.View = &view
					response.Results = results
				}
			case "updates":
				updates, err := h.store.Updates(context.Background(), req.Space, req.After)
				if err != nil {
					response.Error = err.Error()
				} else {
					response.Updates = &updates
				}
			case "snapshot":
				snapshot, err := h.store.SnapshotAt(context.Background(), req.Space, h.currentTime().UnixMilli())
				if err != nil {
					response.Error = err.Error()
				} else {
					snapshot.Connections = auth.ReportConnections(context.Background(), h.custody, snapshot.Connections)
					response.Snapshot = &snapshot
				}
			default:
				if taskCommand(req.Command) {
					taskResponse := h.handleTask(req)
					taskResponse.EngineConfigured = response.EngineConfigured
					response = taskResponse
				} else if connectionCommand(req.Command) {
					connectionResponse := h.handleConnectionCommand(req)
					connectionResponse.EngineConfigured = response.EngineConfigured
					response = connectionResponse
					if response.Error == "" {
						h.notifyRoutineService()
					}
				} else if routineCommand(req.Command) {
					routineResponse := h.handleRoutineCommand(req)
					routineResponse.EngineConfigured = response.EngineConfigured
					response = routineResponse
				} else {
					response.Error = "unknown command"
				}
			}
		}
		var ack chan struct{}
		if stop {
			h.mu.Lock()
			if !h.closing {
				h.closing = true
				ack = make(chan struct{})
				h.stopAck = ack
				if err := h.listener.Close(); err != nil {
					response.Error = err.Error()
				}
			} else {
				response.Error = "host is stopping"
			}
			h.mu.Unlock()
		}
		ensureRoutineResponseSlices(&response)
		err := out.Encode(response)
		if ack != nil {
			close(ack)
			go h.Close()
		}
		if stop || err != nil {
			return
		}
	}
}

// Close stops admission and disconnects attached clients before releasing the lock.
func (h *Host) Close() error {
	h.closeOnce.Do(func() {
		h.mu.Lock()
		h.closing = true
		err := h.listener.Close()
		if errors.Is(err, net.ErrClosed) {
			err = nil
		}
		for conn := range h.active {
			conn.Close()
		}
		h.mu.Unlock()
		if h.shutdownCancel != nil {
			h.shutdownCancel()
		}
		h.clients.Wait()
		if h.workerCancel != nil {
			h.workerCancel()
		}
		h.worker.Wait()
		if h.routineService != nil {
			h.routineService.Wait()
		}
		var oauthErr error
		if h.oauth != nil {
			oauthErr = h.oauth.Close()
		}
		interruptErr := h.store.MarkInterrupted(context.Background())
		storeErr := h.store.Close()
		lockErr := unix.Flock(int(h.lock.Fd()), unix.LOCK_UN)
		closeErr := h.lock.Close()
		transitionErr := runlock.Release(h.transitionLock)
		h.closeErr = errors.Join(err, oauthErr, interruptErr, storeErr, lockErr, closeErr, transitionErr)
	})
	return h.closeErr
}
