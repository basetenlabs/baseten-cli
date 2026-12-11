package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/basetenlabs/baseten-cli/internal/ssh"
)

func init() {
	Register("ssh setup", commandSSHSetup)
	Register("ssh sign", commandSSHSign)
	Register("ssh proxy", commandSSHProxy)
}

func commandSSHSetup(ctx *CommandContext, flags *cmd.SSHSetupFlags) error {
	// Pin the profile this invocation resolves to so connections are
	// deterministic; --profile or BASETEN_PROFILE can still override at connect.
	var profile string
	session, err := ctx.authInfo.Session()
	var required *auth.ErrExplicitProfileRequired
	if err == nil {
		if session.WorkloadIdentity() != nil {
			return cmd.NewErrUsagef("SSH needs a stored profile or an API key; workload identity credentials are not supported")
		}
		profile = session.ProfileName()
	} else if errors.As(err, &required) {
		ctx.Warn("no profile selected to pin; pass --profile to pin one. Connections will use BASETEN_PROFILE.")
	} else if errors.Is(err, huh.ErrUserAborted) || auth.WorkloadIdentityEnvSet() {
		// Sign and proxy would reject the same workload identity variables, so
		// fail here rather than write a config that cannot connect.
		return err
	}
	keyPath, reused, err := ssh.EnsureKeypair()
	if err != nil {
		return err
	}
	// Only pin names safe to embed bare in the config's shell command lines.
	if profile != "" && !ssh.SafeProfileName(profile) {
		ctx.Warnf("profile %q has characters unsafe to embed in SSH config; not pinning it. "+
			"Connections will use BASETEN_PROFILE or the current profile.", profile)
		profile = ""
	}

	// With --append-profile, add to rather than replace the profiles earlier
	// runs pinned: workload hostnames do not name a remote, so a user reaching
	// workloads on several remotes runs setup once per profile and connections
	// try each in turn.
	var profiles []string
	if flags.AppendProfile {
		if profiles, err = ssh.ConfiguredProfiles(); err != nil {
			return err
		}
	}
	if profile != "" && !slices.Contains(profiles, profile) {
		profiles = append(profiles, profile)
	}
	if err := ssh.WriteConfig(keyPath, profiles); err != nil {
		return err
	}

	// The generated config invokes `baseten`; warn if it is not on the PATH,
	// since the SSH connection will run it at connect time.
	if _, err := ctx.Execer().LookPath("baseten"); err != nil {
		ctx.Warn("`baseten` was not found on your PATH; SSH connections will fail until it is.")
	}

	if ctx.JSON {
		ctx.OutputJSON(cmd.SSHSetupResult{
			KeyPath: keyPath, KeyReused: reused, Profile: profile, Profiles: profiles,
		})
		return nil
	}
	if reused {
		ctx.Logf("Reusing existing SSH keypair: %s\n", keyPath)
	} else {
		ctx.Logf("Generated SSH keypair: %s\n", keyPath)
	}
	ctx.LogLine("SSH config updated.")
	if len(profiles) == 1 {
		ctx.Logf("Connections use profile %q by default.\n", profiles[0])
	} else if len(profiles) > 1 {
		ctx.Logf("Connections try profiles %s in order by default.\n", sshQuoteProfiles(profiles))
	}
	ctx.LogLine("Connect with:")
	ctx.Logf("   deployment:    %s\n", inlineCodeStyle.Render("ssh model-<model-id>-<deployment-id>.ssh.baseten.co"))
	ctx.Logf("   environment:   %s\n", inlineCodeStyle.Render("ssh <environment>.model-<model-id>.ssh.baseten.co"))
	ctx.Logf("   training job:  %s\n", inlineCodeStyle.Render("ssh training-job-<job-id>-<node>.ssh.baseten.co"))
	return nil
}

func commandSSHSign(ctx *CommandContext, flags *cmd.SSHSignFlags) error {
	// Try each candidate profile until one signs. A workload lives on one
	// remote, so the others fail (typically "not found"); only when every
	// profile fails is the connection refused, with each profile's reason.
	candidates := sshProfileCandidates(ctx, flags.DefaultProfile)
	var failures []string
	var errs []error
	for i, profile := range candidates {
		if i > 0 {
			ctx.authInfo.Reset()
		}
		ctx.SetDefaultProfile(profile)
		err := sshSignOnce(ctx)
		if err == nil {
			// This profile signed, so a failure to record it is not a reason
			// to try the next one.
			if len(candidates) > 1 {
				if err := ssh.SaveProfileChoice(candidates, ctx.Args[0], profile); err != nil {
					return err
				}
			}
			if ctx.JSON {
				ctx.OutputJSON(struct{}{})
			}
			return nil
		}
		errs = append(errs, err)
		failures = append(failures, fmt.Sprintf("  profile %q: %v", profile, err))
	}
	if len(errs) == 1 {
		return errs[0]
	}
	if sshAllSameError(errs) {
		return fmt.Errorf("%w (tried profiles %s)", errs[0], sshQuoteProfiles(candidates))
	}
	return fmt.Errorf("no configured profile could sign for %s:\n%s", ctx.Args[0], strings.Join(failures, "\n"))
}

func sshSignOnce(ctx *CommandContext) error {
	cacheIdentity, err := ctx.sshCacheIdentity()
	if err != nil {
		return err
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	// The signed cert and proxy authorization are written to disk by Sign; we
	// deliberately do not surface them on stdout.
	_, err = ssh.Sign(ctx, cl, cacheIdentity, ctx.Args[0])
	return err
}

func commandSSHProxy(ctx *CommandContext, flags *cmd.SSHProxyFlags) error {
	// The sign step of this connection ran with the same flags and environment,
	// so it had the same candidates; with several, it recorded which one signed.
	candidates := sshProfileCandidates(ctx, flags.DefaultProfile)
	profile := candidates[0]
	if len(candidates) > 1 {
		var ok bool
		if profile, ok = ssh.LoadProfileChoice(candidates, ctx.Args[0]); !ok {
			return fmt.Errorf("no cached SSH credential for %s; the signing step did not run", ctx.Args[0])
		}
	}
	ctx.SetDefaultProfile(profile)
	cacheIdentity, err := ctx.sshCacheIdentity()
	if err != nil {
		return err
	}
	return ssh.Proxy(ctx, cacheIdentity, ctx.Args[0], ctx.Stdin, ctx.Stdout)
}

// sshProfileCandidates returns the default profiles sign and proxy try, in
// order. When --profile or the environment selects a credential, defaults do
// not apply and the single candidate is that credential. With no defaults the
// single candidate is "", resolving the current profile as before.
func sshProfileCandidates(ctx *CommandContext, defaults []string) []string {
	if len(defaults) == 0 || auth.DefaultProfileOverridden(ctx.authInfo.profileFlag) {
		return []string{""}
	}
	var out []string
	for _, p := range defaults {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func sshQuoteProfiles(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = strconv.Quote(n)
	}
	return strings.Join(quoted, ", ")
}

// sshAllSameError reports whether every error has the same message, as when a
// failure (a bad hostname, a missing keypair) does not depend on the profile.
func sshAllSameError(errs []error) bool {
	for _, err := range errs[1:] {
		if err.Error() != errs[0].Error() {
			return false
		}
	}
	return true
}

// sshCacheIdentity scopes the JWT cache to the credential this invocation
// resolves to. sign and proxy run as separate processes under one ssh connection,
// inheriting the same flags and environment, so both arrive at the same value.
// Must be called after SetDefaultProfile, which the session resolution reads.
func (c *CommandContext) sshCacheIdentity() (string, error) {
	// ssh owns the terminal, so never prompt for a profile.
	c.authInfo.selectProfile = nil
	session, err := c.authInfo.Session()
	var required *auth.ErrExplicitProfileRequired
	if errors.As(err, &required) {
		return "", fmt.Errorf("%w\n  Or pin one for SSH with `baseten ssh setup --profile <profile>`", err)
	} else if err != nil {
		return "", err
	}
	// The JWT cache outlives the process, and a workload identity session's cache
	// identity names the token file rather than the identity it authenticates as.
	if session.WorkloadIdentity() != nil {
		return "", cmd.NewErrUsagef("SSH needs a stored profile or an API key; workload identity credentials are not supported")
	}
	return session.CacheIdentity(), nil
}
