package bench

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// Action changes something while the sale is running. Times are in seconds after the opening.
type Action struct {
	AtSeconds float64 `yaml:"at_seconds"`
	// EverySeconds repeats the action until UntilSeconds.
	EverySeconds float64 `yaml:"every_seconds"`
	UntilSeconds float64 `yaml:"until_seconds"`

	Payfake map[string]any `yaml:"payfake"` // changes only the settings that it names
	Kill    string         `yaml:"kill"`    // a service; one random container of it dies without warning
	Restart string         `yaml:"restart"` // a service
	Toxic   *Toxic         `yaml:"toxic"`

	StartAfterSeconds float64 `yaml:"start_after_seconds"` // until a killed container is started again
	ForSeconds        float64 `yaml:"for_seconds"`         // until a toxic is removed again
}

// Toxic spoils the network between the shop and something it depends on.
type Toxic struct {
	Proxy      string         `yaml:"proxy" json:"-"` // postgres, redis or payfake
	Type       string         `yaml:"type" json:"type"`
	Attributes map[string]any `yaml:"attributes" json:"attributes"`
}

const killPatience = 30 * time.Second

// What a moment does.
const (
	doPayfake = "payfake"
	doKill    = "kill"
	doStart   = "start"
	doRestart = "restart"
	doSpoil   = "spoil"
	doHeal    = "heal"
)

// moment is one thing that happens at one time. An action can stand for many of them.
type moment struct {
	at       float64
	do       string
	target   string
	settings map[string]any
	toxic    *Toxic
}

func (m moment) String() string {
	switch m.do {
	case doPayfake:
		return fmt.Sprintf("payfake %v", m.settings)
	case doSpoil:
		return fmt.Sprintf("network to %s: %s %v", m.target, m.toxic.Type, m.toxic.Attributes)
	case doHeal:
		return "network to " + m.target + " is normal again"
	}
	return m.do + " " + m.target
}

func (a Action) moments() ([]moment, error) {
	var kinds []moment
	if len(a.Payfake) > 0 {
		kinds = append(kinds, moment{do: doPayfake, settings: a.Payfake})
	}
	if a.Kill != "" {
		kinds = append(kinds, moment{do: doKill, target: a.Kill})
	}
	if a.Restart != "" {
		kinds = append(kinds, moment{do: doRestart, target: a.Restart})
	}
	if a.Toxic != nil {
		kinds = append(kinds, moment{do: doSpoil, target: a.Toxic.Proxy, toxic: a.Toxic})
	}
	switch {
	case len(kinds) != 1:
		return nil, errors.New("an action must do exactly one thing")
	case a.AtSeconds < 0 || a.EverySeconds < 0 || (a.EverySeconds > 0) != (a.UntilSeconds > 0):
		return nil, errors.New("at_seconds must not be negative, and every_seconds needs until_seconds")
	case (a.Kill != "") != (a.StartAfterSeconds > 0):
		return nil, errors.New("a killed container must be started again: kill needs start_after_seconds")
	case (a.Toxic != nil) != (a.ForSeconds > 0):
		return nil, errors.New("a toxic must end: toxic needs for_seconds")
	}
	var out []moment
	for n := 0; ; n++ {
		m := kinds[0]
		m.at = a.AtSeconds + float64(n)*a.EverySeconds
		if n > 0 && (a.EverySeconds == 0 || m.at > a.UntilSeconds) {
			return out, nil
		}
		out = append(out, m)
		if a.Kill != "" {
			out = append(out, moment{at: m.at + a.StartAfterSeconds, do: doStart, target: a.Kill})
		}
		if a.Toxic != nil {
			out = append(out, moment{at: m.at + a.ForSeconds, do: doHeal, target: a.Toxic.Proxy, toxic: a.Toxic})
		}
	}
}

// schedule puts everything that will happen in order of time.
func schedule(actions []Action) ([]moment, error) {
	var all []moment
	for i, a := range actions {
		ms, err := a.moments()
		if err != nil {
			return nil, fmt.Errorf("action %d: %w", i+1, err)
		}
		all = append(all, ms...)
	}
	slices.SortStableFunc(all, func(a, b moment) int {
		switch {
		case a.at < b.at:
			return -1
		case a.at > b.at:
			return 1
		}
		return 0
	})
	return all, nil
}

// chaos carries out a schedule and remembers what it broke.
type chaos struct {
	r  *Runner
	mu sync.Mutex // for everything below

	rng  *rand.Rand
	dead map[string][]string // service -> killed containers, oldest first
	log  []happened
}

type happened struct {
	at   float64
	what string
}

func (r *Runner) newChaos(seed uint64) *chaos {
	return &chaos{r: r, rng: rand.New(rand.NewPCG(seed, 1)), dead: map[string][]string{}} // #nosec G404 -- runs must be repeatable
}

// run starts everything at its time. Docker can take seconds on a busy machine, and nothing else may
// come late because of that.
func (c *chaos) run(ctx context.Context, opens time.Time, plan []moment) error {
	errs := make([]error, len(plan))
	var wg sync.WaitGroup
	for i, m := range plan {
		wg.Go(func() {
			select {
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			case <-time.After(time.Until(opens.Add(time.Duration(m.at * float64(time.Second))))):
			}
			what, err := c.do(ctx, m)
			if err != nil {
				errs[i] = fmt.Errorf("%s at %g s: %w", m, m.at, err)
				return
			}
			c.mu.Lock()
			c.log = append(c.log, happened{time.Since(opens).Seconds(), what})
			c.mu.Unlock()
			step("at %5.1f s: %s", time.Since(opens).Seconds(), what)
			c.r.tell(ctx, what)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (c *chaos) do(ctx context.Context, m moment) (string, error) {
	switch m.do {
	case doPayfake:
		return m.String(), c.r.call(ctx, "PATCH", payfakeURL+"/admin/faults", m.settings, http.StatusOK)
	case doKill:
		running, err := containers(ctx, m.target)
		if err != nil {
			return "", err
		}
		if len(running) == 0 {
			return "", errors.New("no container is running")
		}
		c.mu.Lock()
		victim := running[c.rng.IntN(len(running))]
		c.mu.Unlock()
		if err := docker(ctx, "kill", victim); err != nil {
			return "", err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.dead[m.target] = append(c.dead[m.target], victim)
		return "killed " + victim, nil
	case doStart:
		first, err := c.oldestDead(ctx, m.target)
		if err != nil {
			return "", err
		}
		return "started " + first + " again", docker(ctx, "start", first)
	case doRestart:
		running, err := containers(ctx, m.target)
		if err != nil {
			return "", err
		}
		return "restarted " + m.target, docker(ctx, append([]string{"restart"}, running...)...)
	case doSpoil:
		body := map[string]any{"name": m.toxic.Type, "type": m.toxic.Type, "attributes": m.toxic.Attributes}
		return m.String(), c.r.call(ctx, "POST", toxiproxyURL+"/proxies/"+m.target+"/toxics", body, http.StatusOK)
	case doHeal:
		return m.String(), c.r.call(ctx, "DELETE", toxiproxyURL+"/proxies/"+m.target+"/toxics/"+m.toxic.Type, nil, http.StatusNoContent)
	}
	return "", fmt.Errorf("unknown action %q", m.do)
}

// oldestDead takes a killed container of a service. The kill may still be going on.
func (c *chaos) oldestDead(ctx context.Context, service string) (string, error) {
	for deadline := time.Now().Add(killPatience); time.Now().Before(deadline); {
		c.mu.Lock()
		if names := c.dead[service]; len(names) > 0 {
			c.dead[service] = names[1:]
			c.mu.Unlock()
			return names[0], nil
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", errors.New("no container was killed")
}

// repair undoes everything that the schedule may have left broken.
func (c *chaos) repair(ctx context.Context) error {
	errs := []error{
		c.r.call(ctx, "POST", toxiproxyURL+"/reset", nil, http.StatusNoContent),
		c.r.call(ctx, "POST", payfakeURL+"/admin/faults", map[string]any{}, http.StatusOK),
	}
	for _, service := range slices.Sorted(maps.Keys(c.dead)) {
		for _, name := range c.dead[service] {
			errs = append(errs, docker(ctx, "start", name))
		}
		delete(c.dead, service)
	}
	return errors.Join(errs...)
}

// tell shows an event on the dashboard. It is only for show, so a failure does not matter.
func (r *Runner) tell(ctx context.Context, what string) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_ = r.call(ctx, "POST", auditorURL+"/events", map[string]string{"text": what}, http.StatusNoContent)
}

// containers returns the names of the running containers of a service.
func containers(ctx context.Context, service string) ([]string, error) {
	out, err := exec.CommandContext(ctx, "docker", "ps", "--format", "{{.Names}}",
		"--filter", "label=com.docker.compose.project="+project, "--filter", "label=com.docker.compose.service="+service).Output() // #nosec G204 -- from our own experiment files
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	names := strings.Fields(string(out))
	slices.Sort(names)
	return names, nil
}

func docker(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput() // #nosec G204 -- from our own experiment files
	if err != nil {
		return fmt.Errorf("docker %s: %w: %s", args[0], err, out)
	}
	return nil
}
