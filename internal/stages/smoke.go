package stages

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mcpkg/mcpkg/internal/launch"
	"github.com/mcpkg/mcpkg/internal/mcpclient"
	"github.com/mcpkg/mcpkg/internal/model"
	"github.com/mcpkg/mcpkg/internal/pipeline"
	"github.com/mcpkg/mcpkg/internal/queue"
	"github.com/mcpkg/mcpkg/internal/sandbox"
	"github.com/mcpkg/mcpkg/internal/scan"
)

// Smoke is hook 3: install in a sandbox, start with no network, run the MCP
// handshake (initialize + tools/list). Pass/fail is decided by protocol
// responses and exit codes, never by an LLM.
type Smoke struct {
	D              *Deps
	Runner         sandbox.Runner // nil when SANDBOX=off
	InstallTimeout time.Duration
	StartTimeout   time.Duration
	AllowPrivate   bool          // tests only: allow remote checks against localhost
	RemoteGap      time.Duration // between checks to one site from this worker; 0 means 5 s
	HangGrace      time.Duration // a check this long past its deadline is cut off; 0 means 20 s

	sitesOnce sync.Once
	sites     *siteTurns
}

// Name implements pipeline.Stage.
func (s *Smoke) Name() string { return "smoke" }

// Run implements pipeline.Stage.
func (s *Smoke) Run(ctx context.Context, tools []*model.Tool) []pipeline.Result {
	out := make([]pipeline.Result, len(tools))
	for i, t := range tools {
		out[i] = s.one(ctx, t)
	}
	return out
}

func (s *Smoke) one(ctx context.Context, t *model.Tool) pipeline.Result {
	sm := &model.Smoke{CheckedAt: s.D.now(), Version: t.Version}
	pathPH := "/tmp/mcpkg-smoke"
	jobID := fmt.Sprintf("%d-%d", t.ID, time.Now().UnixNano()%1e9)
	if s.Runner != nil {
		pathPH = s.Runner.PathPlaceholder(sandbox.Job{ID: jobID})
	}
	plan := launch.Choose(t, pathPH)
	sm.Method = plan.Kind
	fields := map[string]any{}
	var notes []string

	switch plan.Kind {
	case "none":
		sm.Status, sm.SkipReason = "skipped", plan.SkipReason
	case "remote":
		sm.Command = plan.Remote.URL
		site := siteOf(plan.Remote.URL)
		turns := s.turns()
		wait, ok := turns.take(site, time.Now(), s.remoteGap())
		if !ok {
			// Other checks to this site come first: give the slot back.
			return pipeline.Result{Err: &queue.ErrRateLimited{Until: s.D.now().Add(wait + jitter(5*time.Minute))}}
		}
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return pipeline.Result{Err: &queue.ErrRateLimited{Until: s.D.now().Add(time.Minute)}}
			}
		}
		hctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		client := mcpclient.SafeHTTPClient(40*time.Second, s.AllowPrivate)
		start := time.Now()
		info, err := mcpclient.HandshakeHTTPLog(hctx, client, plan.Remote.URL, plan.Remote.Type, nil,
			s.D.Log.With("component", "mcpclient", "tool", t.Slug))
		cancel()
		sm.StartupMs = time.Since(start).Milliseconds()
		s.applyInfo(sm, info)
		sm.Status, sm.CredentialHint = Classify(info, err, "")
		if err != nil {
			sm.Error = truncate(err.Error(), 500)
		}
		if mcpclient.RateLimited(err) {
			// The host refused because of how often we call, not because the
			// server is broken (issue N41): pause this site and retry later, a
			// few times, without using an attempt.
			turns.backOff(site, time.Now(), siteBackoff)
			if turns.limited(t.ID) <= maxRateLimitRetries {
				return pipeline.Result{Err: fmt.Errorf("%s rate-limited the check: %w", site,
					&queue.ErrRateLimited{Until: s.D.now().Add(rateLimitRetry + jitter(5*time.Minute))})}
			}
			sm.Status, sm.SkipReason = "skipped", "the host kept rate-limiting our checks"
		}
	default:
		if s.Runner == nil {
			sm.Status, sm.SkipReason = "skipped", "sandbox disabled on this worker"
			break
		}
		job := sandbox.Job{ID: jobID, Kind: plan.Kind, Package: plan.Package.Identifier, Version: plan.Package.Version,
			PreferBin: plan.PreferBin, EntryPoints: plan.EntryPoints, Args: plan.Args, Env: plan.Env}
		bin, err := s.sandboxed(ctx, job, sm, t.Slug)
		if err != nil {
			return pipeline.Result{Err: err}
		}
		// A Python server written for the mcp 1.x SDK stops starting once its
		// unpinned dependency resolves to mcp 2.x (issue N41). Try once more
		// with mcp<2; when that works, the result and the install commands say
		// so.
		if plan.Kind == "pypi" && sm.Status == "broken" && mcp1Only.MatchString(sm.LogTail) {
			if dl, ok := ctx.Deadline(); ok && time.Until(dl) < pinRetryMin {
				notes = append(notes, "smoke: no time left to retry with mcp<2")
			} else {
				retry := &model.Smoke{CheckedAt: sm.CheckedAt, Version: sm.Version, Method: sm.Method, Pins: []string{"mcp<2"}}
				job.ID, job.Extra = job.ID+"-pin", retry.Pins
				rbin, err := s.sandboxed(ctx, job, retry, t.Slug)
				if err != nil {
					return pipeline.Result{Err: err}
				}
				if retry.Status == "broken" || retry.Status == "install_failed" {
					notes = append(notes, "smoke: also fails with mcp<2")
				} else {
					sm, bin = retry, rbin
					notes = append(notes, "smoke: starts only with mcp<2")
				}
			}
		}
		// Remember the resolved executable so install instructions are exact.
		if bin != "" && plan.PackageIdx < len(t.Packages) && t.Packages[plan.PackageIdx].Bin != bin {
			pkgs := append([]model.Package(nil), t.Packages...)
			pkgs[plan.PackageIdx].Bin = bin
			fields["packages"] = pkgs
		}
	}
	for _, tool := range sm.Tools {
		sm.DescriptionFindings = append(sm.DescriptionFindings, scan.Text("tool:"+tool.Name, tool.Name+"\n"+tool.Title+"\n"+tool.Description)...)
	}
	fields["smoke"] = sm
	fields["smoke_status"] = sm.Status
	res := pipeline.Result{Decision: pipeline.Continue, Fields: fields, Notes: append(notes, "smoke: "+sm.Status)}
	if len(sm.DescriptionFindings) > 0 {
		res.Review = "tool-description-findings"
		res.Notes = append(res.Notes, fmt.Sprintf("%d suspicious tool descriptions", len(sm.DescriptionFindings)))
	}
	return res
}

func (s *Smoke) applyInfo(sm *model.Smoke, info *mcpclient.Info) {
	if info == nil {
		return
	}
	sm.ProtocolVersion, sm.ServerName, sm.ServerVersion = info.ProtocolVersion, info.ServerName, info.ServerVersion
	sm.Capabilities, sm.Tools = info.Capabilities, info.Tools
	sm.PromptsCount, sm.ResourcesCount, sm.StdoutPollution = info.PromptsCount, info.ResourcesCount, info.StdoutPollution
}

// sandboxed installs job's package, starts it with no network and runs the
// MCP handshake, recording the outcome in sm. It returns the executable when
// the handshake ran. An error means the check failed, not the package: the
// job is retried later, without using an attempt when the worker was at fault.
//
// A check still running well past its deadline is stuck on the server's pipes
// (issue N42). Removing its containers ends the docker CLI under it, which
// unblocks it; what it then records is not the server's doing, so it is an
// error.
func (s *Smoke) sandboxed(ctx context.Context, job sandbox.Job, sm *model.Smoke, slug string) (string, error) {
	defer s.Runner.Cleanup(job)
	finished, cut := make(chan struct{}), make(chan struct{})
	go func() {
		select {
		case <-finished:
			return
		case <-ctx.Done():
		}
		select {
		case <-finished:
		case <-time.After(s.hangGrace()):
			close(cut)
			s.D.Log.Warn("smoke check stuck past its deadline; removing its containers", "tool", slug, "job", job.ID)
			s.Runner.Cleanup(job)
		}
	}()
	bin, err := s.check(ctx, job, sm, slug)
	close(finished)
	select {
	case <-cut:
		return "", fmt.Errorf("the check hung %v past its deadline; its containers were removed", s.hangGrace())
	default:
		return bin, err
	}
}

// check does the work of sandboxed.
func (s *Smoke) check(ctx context.Context, job sandbox.Job, sm *model.Smoke, slug string) (string, error) {
	sm.Sandbox = s.Runner.Name()
	sm.Package = job.Package
	ictx, cancel := context.WithTimeout(ctx, s.installTimeout())
	start := time.Now()
	bin, log, err := s.Runner.Install(ictx, job)
	cancel()
	sm.InstallMs = time.Since(start).Milliseconds()
	if err != nil {
		if errors.Is(err, sandbox.ErrInfra) {
			return "", deferIfInfra(err, s.D.now()) // not the tool's fault: retry later
		}
		sm.Status, sm.Error, sm.LogTail = "install_failed", truncate(err.Error(), 500), redact(tailString(log, 2000), job.Env)
		return "", nil
	}
	sm.Bin = bin
	proc, err := s.Runner.Start(ctx, job, bin)
	if err != nil {
		if errors.Is(err, sandbox.ErrInfra) {
			return "", deferIfInfra(err, s.D.now())
		}
		sm.Status, sm.Error = "broken", truncate(err.Error(), 500)
		return "", nil
	}
	sm.Command = proc.Display
	hctx, hcancel := context.WithTimeout(ctx, s.startTimeout())
	start = time.Now()
	info, herr := mcpclient.HandshakeStdioLog(hctx, proc.Stdin, proc.Stdout,
		s.D.Log.With("component", "mcpclient", "tool", slug))
	hcancel()
	sm.StartupMs = time.Since(start).Milliseconds()
	proc.Close()
	stderr := proc.Stderr()
	s.applyInfo(sm, info)
	sm.Status, sm.CredentialHint = Classify(info, herr, stderr)
	if herr != nil {
		sm.Error = truncate(herr.Error(), 500)
	}
	if sm.Status != "works" {
		sm.LogTail = redact(tailString(stderr, 2000), job.Env)
	}
	return bin, nil
}

const (
	defaultRemoteGap    = 5 * time.Second  // between checks to one site, per worker
	maxSiteWait         = 15 * time.Second // a longer wait gives the slot back
	siteBackoff         = 2 * time.Minute  // pause for a site after it rate-limits us
	rateLimitRetry      = 15 * time.Minute
	maxRateLimitRetries = 3
	pinRetryMin         = 90 * time.Second // time left that a retry with mcp<2 needs
)

// mcp1Only matches how a Python server written for the mcp 1.x SDK fails to
// start against mcp 2.x: FastMCP moved, and the low-level Server decorators
// and some exports went away.
var mcp1Only = regexp.MustCompile(`No module named 'mcp\.server\.fastmcp|cannot import name '\w+' from 'mcp[.']|'Server' object has no attribute 'list_\w+'`)

func (s *Smoke) remoteGap() time.Duration {
	if s.RemoteGap > 0 {
		return s.RemoteGap
	}
	return defaultRemoteGap
}

func (s *Smoke) turns() *siteTurns {
	s.sitesOnce.Do(func() { s.sites = &siteTurns{next: map[string]time.Time{}, limits: map[int64]int{}} })
	return s.sites
}

// siteTurns spaces out one worker's remote checks to each site, so a platform
// that hosts many servers is not called by every slot at once.
type siteTurns struct {
	mu     sync.Mutex
	next   map[string]time.Time
	limits map[int64]int // rate-limited checks per tool
}

// take reserves the site's next turn and returns how long to wait for it.
// When that is longer than maxSiteWait it reserves nothing and returns false.
func (st *siteTurns) take(site string, now time.Time, gap time.Duration) (time.Duration, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	at := st.next[site]
	if at.Before(now) {
		at = now
	}
	if wait := at.Sub(now); wait > maxSiteWait {
		return wait, false
	}
	st.next[site] = at.Add(gap)
	return at.Sub(now), true
}

// backOff keeps the site's next turn at least d away.
func (st *siteTurns) backOff(site string, now time.Time, d time.Duration) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if at := now.Add(d); st.next[site].Before(at) {
		st.next[site] = at
	}
}

// limited counts one more rate-limited check of a tool and returns the total.
func (st *siteTurns) limited(toolID int64) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.limits[toolID]++
	return st.limits[toolID]
}

// siteOf approximates who operates a URL's host by its last two labels, so
// abby.usefulapi.io and 7shifts.usefulapi.io count as one site.
func siteOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return raw
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil {
		return host
	}
	labels := strings.Split(host, ".")
	if len(labels) <= 2 {
		return host
	}
	return strings.Join(labels[len(labels)-2:], ".")
}

// jitter returns a random duration in [0, d), to spread retries out.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(d)))
}

func (s *Smoke) installTimeout() time.Duration {
	if s.InstallTimeout > 0 {
		return s.InstallTimeout
	}
	return 4 * time.Minute
}

func (s *Smoke) startTimeout() time.Duration {
	if s.StartTimeout > 0 {
		return s.StartTimeout
	}
	return 45 * time.Second
}

func (s *Smoke) hangGrace() time.Duration {
	if s.HangGrace > 0 {
		return s.HangGrace
	}
	return 20 * time.Second
}

var credRe = regexp.MustCompile(`(?i)(api[_ -]?key|access[_ -]?token|auth[_ -]?token|bearer|secret[_ -]?key|client[_ -]?secret|credential|unauthori[sz]ed|\b401\b|\b403\b|forbidden|invalid[_ -](api[_ -]?)?(key|token)|missing[^\n]{0,40}\b(env|environment|variable|key|token)\b|(environment variable|env var)[^\n]{0,40}(not set|is required|required|must be set|missing)|\bis not set\b|must be set|not configured|please (set|provide)|sign[ -]?in|log ?in required|` + launch.Placeholder + `)`)

// Classify maps a handshake outcome to a smoke status. Deterministic by design.
func Classify(info *mcpclient.Info, err error, logs string) (status string, credentialHint bool) {
	text := logs
	if err != nil {
		text += "\n" + err.Error()
	}
	if info != nil {
		text += "\n" + info.ToolsError
	}
	credentialHint = credRe.MatchString(text)
	switch {
	case err == nil && info != nil:
		if info.ToolsError != "" && credentialHint && len(info.Tools) == 0 {
			return "needs_credentials", true
		}
		return "works", credentialHint
	case errors.Is(err, mcpclient.ErrAuthRequired):
		return "auth_required", true
	case credentialHint:
		return "needs_credentials", true
	default:
		return "broken", false
	}
}

// redact removes placeholder/env values from logs before storing them.
func redact(s string, env map[string]string) string {
	for _, v := range env {
		if len(v) >= 6 && v != launch.Placeholder {
			s = strings.ReplaceAll(s, v, "***")
		}
	}
	return s
}
