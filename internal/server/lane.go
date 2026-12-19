package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jtsang4/lanesh/internal/mcp"
	"github.com/jtsang4/lanesh/internal/protocol"
	"github.com/jtsang4/lanesh/internal/runner"
	"github.com/jtsang4/lanesh/internal/store"
)

// MachineView combines a membership with its live connection state.
type MachineView struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	OS          string               `json:"os"`
	Arch        string               `json:"arch"`
	Hostname    string               `json:"hostname"`
	Version     string               `json:"version"`
	Online      bool                 `json:"online"`
	ConnectedAt *time.Time           `json:"connected_at,omitempty"`
	LastSeen    time.Time            `json:"last_seen"`
	JoinedAt    time.Time            `json:"joined_at"`
	Policy      protocol.Policy      `json:"policy"`
	SkillCount  int                  `json:"skill_count"`
	SkillsHash  string               `json:"skills_hash"`
	Environment protocol.Environment `json:"environment"`
	Features    []string             `json:"features,omitempty"`
}

func (s *Server) machineViews(ctx context.Context, laneID string) ([]MachineView, error) {
	ms, err := s.store.ListMemberships(ctx, laneID)
	if err != nil {
		return nil, err
	}
	live := s.hub.Lane(laneID)
	out := make([]MachineView, 0, len(ms))
	for _, m := range ms {
		v := MachineView{
			ID: m.Machine.ID, Name: m.DisplayName, OS: m.Machine.OS, Arch: m.Machine.Arch, Hostname: m.Machine.Hostname,
			Version: m.Machine.Version, LastSeen: m.LastSeen, JoinedAt: m.JoinedAt, Policy: m.Policy,
		}
		if c := live[m.Machine.ID]; c != nil {
			env, idx := c.State()
			v.Online, v.Policy, v.Version, v.Features = true, c.Hello.Policy, c.Hello.Version, c.Hello.Features
			t := c.Connected
			v.ConnectedAt = &t
			v.LastSeen = time.Now()
			v.Environment = env
			if idx.Hash != "" {
				v.SkillCount, v.SkillsHash = len(idx.Skills), idx.Hash
			} else {
				v.SkillCount, v.SkillsHash = c.Hello.SkillCount, c.Hello.SkillsHash
			}
		} else if idx, _, err := s.store.Skills(ctx, laneID, m.Machine.ID); err == nil {
			v.SkillCount, v.SkillsHash = len(idx.Skills), idx.Hash
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) resolveMachine(ctx context.Context, laneID, ref string) (MachineView, error) {
	views, err := s.machineViews(ctx, laneID)
	if err != nil {
		return MachineView{}, err
	}
	ref = strings.TrimSpace(ref)
	// IDs take precedence over names.
	for _, v := range views {
		if v.ID == ref {
			return v, nil
		}
	}
	for _, v := range views {
		if strings.EqualFold(v.Name, ref) {
			return v, nil
		}
	}
	names := make([]string, 0, len(views))
	for _, v := range views {
		names = append(names, v.Name)
	}
	return MachineView{}, fmt.Errorf("no machine %q in this lane (machines: %s)", ref, strings.Join(names, ", "))
}

func (s *Server) methodTimeout(method string, params any) time.Duration {
	if s.rpcTimeoutOverride > 0 {
		return s.rpcTimeoutOverride
	}
	const margin = 15 * time.Second
	switch method {
	case protocol.MethodDescribe, protocol.MethodStat, protocol.MethodPathInspect:
		return 20 * time.Second
	case protocol.MethodFileGrep, protocol.MethodSkillGrep:
		return 45 * time.Second
	case protocol.MethodExecStart:
		if p, ok := params.(protocol.ExecParams); ok {
			if p.Background {
				return margin
			}
			wait := runner.DefaultWait
			if p.TimeoutMS > 0 {
				wait = min(time.Duration(p.TimeoutMS)*time.Millisecond, runner.MaxWait)
			}
			return wait + margin
		}
		return 45 * time.Second
	case protocol.MethodJobRead:
		if p, ok := params.(protocol.JobReadParams); ok {
			wait := time.Duration(p.WaitMS) * time.Millisecond
			if wait <= 0 && (p.WaitUntil != "" || p.Match != "") {
				wait = runner.DefaultWait
			}
			wait = min(max(wait, 0), runner.MaxReadWait)
			return max(wait+margin, 20*time.Second)
		}
		return 45 * time.Second
	default:
		return 30 * time.Second
	}
}

func (s *Server) call(ctx context.Context, laneID, machineID, method string, params, out any) error {
	c := s.hub.Get(laneID, machineID)
	if c == nil {
		return ErrOffline
	}
	timeout := s.methodTimeout(method, params)
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := c.Call(callCtx, method, params, out)
	if err != nil && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		name := c.Name()
		if name == "" {
			name = c.Hello.Name
		}
		if name == "" {
			name = machineID
		}
		dur := timeout.Round(time.Second)
		if dur == 0 {
			dur = timeout.Round(time.Millisecond)
		}
		return protocol.Errorf(protocol.CodeTimeout,
			"machine %q did not respond within %s (it may be asleep, unreachable, or waiting on an OS privacy prompt)",
			name, dur)
	}
	if err == nil && method == protocol.MethodExecStart {
		if st, ok := out.(*protocol.JobStatus); ok && st.JobID != "" {
			s.jobs.remember(laneID, st.JobID, machineID)
		}
	}
	return err
}

type jobRouteKey struct {
	laneID string
	jobID  string
}

type jobRouteEntry struct {
	machineID string
	seen      time.Time
}

const (
	jobRouteTTL        = 2 * time.Hour
	jobRouteMaxEntries = 4096
)

// jobRouter caches which machine owns a recently seen job_id so job_read and
// job_kill do not require the caller to repeat machine.
type jobRouter struct {
	mu      sync.Mutex
	entries map[jobRouteKey]jobRouteEntry
}

func newJobRouter() *jobRouter {
	return &jobRouter{entries: map[jobRouteKey]jobRouteEntry{}}
}

func (r *jobRouter) remember(laneID, jobID, machineID string) {
	if laneID == "" || jobID == "" || machineID == "" {
		return
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.entries) >= jobRouteMaxEntries {
		cutoff := now.Add(-jobRouteTTL)
		for k, v := range r.entries {
			if v.seen.Before(cutoff) {
				delete(r.entries, k)
			}
		}
		if len(r.entries) >= jobRouteMaxEntries {
			// Evict oldest entry when all entries are fresh.
			var oldestKey jobRouteKey
			var oldestTime time.Time
			for k, v := range r.entries {
				if oldestTime.IsZero() || v.seen.Before(oldestTime) {
					oldestKey, oldestTime = k, v.seen
				}
			}
			delete(r.entries, oldestKey)
		}
	}
	r.entries[jobRouteKey{laneID: laneID, jobID: jobID}] = jobRouteEntry{machineID: machineID, seen: now}
}

func (r *jobRouter) lookup(laneID, jobID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[jobRouteKey{laneID: laneID, jobID: jobID}]
	if !ok {
		return ""
	}
	if time.Since(e.seen) > jobRouteTTL {
		delete(r.entries, jobRouteKey{laneID: laneID, jobID: jobID})
		return ""
	}
	return e.machineID
}

// resolveJobMachine finds the online machine owning jobID in laneID, first
// checking the in-memory route cache and falling back to querying online
// machines (e.g. after a server restart while daemons kept their jobs).
func (s *Server) resolveJobMachine(ctx context.Context, laneID, jobID string) (MachineView, error) {
	if machineID := s.jobs.lookup(laneID, jobID); machineID != "" {
		m, err := s.resolveMachine(ctx, laneID, machineID)
		if err == nil {
			if !m.Online {
				return MachineView{}, fmt.Errorf("machine %q is offline (last seen %s)", m.Name, m.LastSeen.UTC().Format("2006-01-02 15:04 UTC"))
			}
			return m, nil
		}
	}

	views, err := s.machineViews(ctx, laneID)
	if err != nil {
		return MachineView{}, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var (
		mu    sync.Mutex
		found *MachineView
		wg    sync.WaitGroup
	)
	for _, v := range views {
		if !v.Online || !v.Policy.AllowExec {
			continue
		}
		mv := v
		wg.Go(func() {
			var res protocol.JobListResult
			if err := s.call(probeCtx, laneID, mv.ID, protocol.MethodJobList, protocol.JobListParams{}, &res); err != nil {
				return
			}
			for _, j := range res.Jobs {
				if j.JobID == jobID {
					s.jobs.remember(laneID, jobID, mv.ID)
					mu.Lock()
					if found == nil {
						c := mv
						found = &c
					}
					mu.Unlock()
					cancel()
					return
				}
			}
		})
	}
	wg.Wait()
	if found != nil {
		return *found, nil
	}
	return MachineView{}, fmt.Errorf("job %q not found on any online machine in this lane (pass machine if needed)", jobID)
}

// transfer streams from_path on one machine to to_path on another.
func (s *Server) transfer(ctx context.Context, laneID, fromID, fromPath, toID, toPath string, overwrite bool) (protocol.TransferResult, error) {
	var src, dst protocol.StatResult
	if err := s.call(ctx, laneID, fromID, protocol.MethodStat, protocol.StatParams{Path: fromPath}, &src); err != nil {
		return protocol.TransferResult{}, err
	}
	if !src.Exists {
		return protocol.TransferResult{}, fmt.Errorf("source %s does not exist", src.Path)
	}
	if err := s.call(ctx, laneID, toID, protocol.MethodStat, protocol.StatParams{Path: toPath}, &dst); err != nil {
		return protocol.TransferResult{}, err
	}
	if dst.Exists && !overwrite {
		return protocol.TransferResult{}, fmt.Errorf("destination %s already exists (set overwrite to replace it)", dst.Path)
	}

	// Negotiate on the same connections that carry the calls, so that a
	// machine reconnecting with another build in between cannot get an
	// encoding it does not support.
	from, to := s.hub.Get(laneID, fromID), s.hub.Get(laneID, toID)
	if from == nil || to == nil {
		return protocol.TransferResult{}, ErrOffline
	}
	partBytes, encoding := transferOptions(from.Hello, to.Hello, s.cfg.TransferPartBytes, s.cfg.TransferMaxBytes, !s.cfg.DisableTransferGzip)
	id, ticket, err := s.transfers.create(laneID)
	if err != nil {
		return protocol.TransferResult{}, err
	}
	defer s.transfers.remove(id)
	ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()

	type result struct {
		res protocol.TransferResult
		err error
	}
	sendCh, recvCh := make(chan result, 1), make(chan result, 1)
	go func() {
		var r protocol.TransferResult
		err := from.Call(ctx, protocol.MethodTransferSend, protocol.TransferParams{
			TransferID: id, URL: "/transfers/" + id + "/upload", Ticket: ticket, Path: fromPath,
			PartBytes: partBytes, Encoding: encoding,
		}, &r)
		switch {
		case err != nil:
			s.transfers.cancel(id, sideSource, err)
		case !s.transfers.uploaded(ctx, id):
			err = errStreamIncomplete
			if ctx.Err() != nil {
				err = ctx.Err() // timed out or cancelled while checking
			}
			s.transfers.cancel(id, sideSource, err)
		}
		sendCh <- result{r, err}
	}()
	go func() {
		var r protocol.TransferResult
		err := to.Call(ctx, protocol.MethodTransferReceive, protocol.TransferParams{
			TransferID: id, URL: "/transfers/" + id + "/download", Ticket: ticket, Path: toPath, Overwrite: overwrite,
			Encoding: encoding,
		}, &r)
		if err != nil {
			s.transfers.cancel(id, sideDestination, err)
		}
		recvCh <- result{r, err}
	}()
	sent, recv := <-sendCh, <-recvCh
	if recv.err != nil && sent.err != nil && s.transfers.destinationFailedFirst(id) {
		// The destination failed first, which stopped the source; say why.
		return protocol.TransferResult{}, fmt.Errorf("destination: %w", recv.err)
	}
	if sent.err != nil {
		return protocol.TransferResult{}, fmt.Errorf("source: %w", sent.err)
	}
	if recv.err != nil {
		return protocol.TransferResult{}, fmt.Errorf("destination: %w", recv.err)
	}
	if sent.res.SHA256 != recv.res.SHA256 {
		return protocol.TransferResult{}, errors.New("checksum mismatch between source and destination")
	}
	return recv.res, nil
}

// errStreamIncomplete: the source finished, but the end of its stream never
// arrived (it reports its checksum even when the answer to its final part was
// lost).
var errStreamIncomplete = errors.New("the stream did not arrive completely")

// transferOptions picks the upload part size and stream encoding that both
// machines support. Older daemons upload in one request, uncompressed.
func transferOptions(from, to protocol.Hello, partBytes, maxBytes int64, gzip bool) (int64, string) {
	if !from.HasFeature(protocol.FeatureTransferParts) {
		partBytes = 0
	}
	// The transfer limit counts the bytes passing through the server; only
	// for an uncompressed stream does it also bound what the receiver writes.
	encoding := ""
	if gzip && maxBytes <= 0 && from.HasFeature(protocol.FeatureTransferGzip) && to.HasFeature(protocol.FeatureTransferGzip) {
		encoding = protocol.EncodingGzip
	}
	return partBytes, encoding
}

// backend adapts the server to mcp.Backend.
type backend struct{ s *Server }

func toMCP(v MachineView) mcp.Machine {
	return mcp.Machine{
		ID: v.ID, Name: v.Name, OS: v.OS, Arch: v.Arch, Version: v.Version, Online: v.Online, LastSeen: v.LastSeen,
		Shell: v.Environment.DefaultShell, Policy: v.Policy, SkillCount: v.SkillCount, SkillsHash: v.SkillsHash,
		Features: v.Features,
	}
}

func (b backend) Machines(ctx context.Context, laneID string) ([]mcp.Machine, error) {
	views, err := b.s.machineViews(ctx, laneID)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.Machine, 0, len(views))
	for _, v := range views {
		out = append(out, toMCP(v))
	}
	return out, nil
}

func (b backend) Resolve(ctx context.Context, laneID, ref string) (mcp.Machine, error) {
	v, err := b.s.resolveMachine(ctx, laneID, ref)
	return toMCP(v), err
}

func (b backend) ResolveJobMachine(ctx context.Context, laneID, jobID string) (mcp.Machine, error) {
	v, err := b.s.resolveJobMachine(ctx, laneID, jobID)
	return toMCP(v), err
}

func (b backend) Call(ctx context.Context, laneID, machineID, method string, params, out any) error {
	return b.s.call(ctx, laneID, machineID, method, params, out)
}

func (b backend) Transfer(ctx context.Context, laneID string, from, to mcp.Machine, fromPath, toPath string, overwrite bool) (protocol.TransferResult, error) {
	return b.s.transfer(ctx, laneID, from.ID, fromPath, to.ID, toPath, overwrite)
}

func (b backend) Audit(ctx context.Context, e store.AuditEntry) { b.s.audit(ctx, e) }

func (b backend) UpdateSkills(ctx context.Context, laneID, machineID string, idx protocol.SkillIndex) {
	if c := b.s.hub.Get(laneID, machineID); c != nil {
		c.setSkills(idx)
	}
	_ = b.s.store.SaveSkills(context.WithoutCancel(ctx), laneID, machineID, idx)
}

func (b backend) LaneSkills(ctx context.Context, laneID string) map[string]protocol.SkillIndex {
	views, err := b.s.machineViews(ctx, laneID)
	if err != nil {
		return nil
	}
	out := make(map[string]protocol.SkillIndex, len(views))
	for _, v := range views {
		out[v.ID] = b.s.skillIndex(ctx, laneID, v.ID)
	}
	return out
}

// skillIndex returns a machine's live skill index, or its last snapshot when
// it is offline or has not reported one on this connection yet.
func (s *Server) skillIndex(ctx context.Context, laneID, machineID string) protocol.SkillIndex {
	var idx protocol.SkillIndex
	if c := s.hub.Get(laneID, machineID); c != nil {
		_, idx = c.State()
	}
	if idx.Hash == "" {
		idx, _, _ = s.store.Skills(ctx, laneID, machineID)
	}
	return idx
}

func (b backend) SkillHistory(ctx context.Context, laneID, machineID string) []protocol.SkillIndex {
	hist, err := b.s.store.SkillHistory(ctx, laneID, machineID)
	if err != nil {
		return nil
	}
	return hist
}

// laneServers caches one MCP server per lane, rebuilt when the lane's
// instructions (which include its machine roster) change.
type laneServers struct {
	mu      sync.Mutex
	servers map[string]laneServer
}

type laneServer struct {
	instructions string
	server       *sdkmcp.Server
}

// mcpServer returns the MCP server for a lane, with instructions describing
// the lane as it is now.
func (s *Server) mcpServer(r *http.Request) *sdkmcp.Server {
	laneID := r.PathValue("lane")
	var machines []mcp.Machine
	if views, err := s.machineViews(r.Context(), laneID); err == nil {
		for _, v := range views {
			machines = append(machines, toMCP(v))
		}
	}
	var projects []string
	if ps, err := s.store.ListProjects(r.Context(), laneID); err == nil {
		counts, _, _ := s.store.ActiveTodoCounts(r.Context(), laneID)
		for _, p := range ps {
			label := p.Name
			if n := counts[p.ID].Active; n == 1 {
				label += " (1 todo)"
			} else if n > 1 {
				label += fmt.Sprintf(" (%d todos)", n)
			}
			projects = append(projects, label)
		}
	}
	instructions := mcp.Instructions(machines, projects)

	s.lanes.mu.Lock()
	defer s.lanes.mu.Unlock()
	if ls, ok := s.lanes.servers[laneID]; ok && ls.instructions == instructions {
		return ls.server
	}
	srv := mcp.NewServer(backend{s}, s.briefings, instructions)
	s.lanes.servers[laneID] = laneServer{instructions: instructions, server: srv}
	return srv
}

// mcpHandler serves the MCP endpoint, authenticating access keys per lane.
func (s *Server) mcpHandler() http.Handler {
	handler := sdkmcp.NewStreamableHTTPHandler(s.mcpServer, &sdkmcp.StreamableHTTPOptions{
		SessionTimeout: 24 * time.Hour,
		// Requests are authenticated with access keys, and deployments commonly
		// sit behind a reverse proxy on the same host.
		DisableLocalhostProtection: true,
	})
	verify := func(ctx context.Context, token string, r *http.Request) (*sdkauth.TokenInfo, error) {
		laneID := r.PathValue("lane")
		key, err := s.store.ValidateKey(ctx, laneID, store.KindAccess, token)
		if err != nil {
			return nil, sdkauth.ErrInvalidToken
		}
		exp := time.Now().Add(365 * 24 * time.Hour)
		if key.ExpiresAt != nil {
			exp = *key.ExpiresAt
		}
		return &sdkauth.TokenInfo{
			UserID: key.ID, Expiration: exp,
			Extra: map[string]any{mcp.ExtraLane: laneID, mcp.ExtraKey: key.ID},
		}, nil
	}
	protected := sdkauth.RequireBearerToken(verify, nil)(keepSSEAlive(handler, s.cfg.SSEHeartbeat))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Header.Get("Authorization") == "" && q.Get("key") != "" {
			r.Header.Set("Authorization", "Bearer "+q.Get("key"))
		}
		if m := q.Get("machine"); m != "" && r.Header.Get(mcp.HeaderMachine) == "" {
			r.Header.Set(mcp.HeaderMachine, m)
		}
		protected.ServeHTTP(w, r)
	})
}
