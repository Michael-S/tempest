package bundle

import (
	"fmt"
	"strings"
)

// ServiceConfig holds the paths and identities the systemd unit is rendered
// for. The bundle installer substitutes these into the shipped unit template
// so one bundle can install under any --prefix, --user and --group.
type ServiceConfig struct {
	User          string
	Group         string
	Bindir        string
	Localstatedir string
	TempDir       string
	EnvFile       string
}

// ServiceUnitTemplate returns the tempest.service template shipped in the
// release bundle. Its placeholders (@USER@, @GROUP@, @ENVFILE@, @BINDIR@,
// @LOCALSTATEDIR@, @TEMPDIR@) are replaced by RenderServiceUnit.
//
// The hardening directives are kept deliberately permissive where the grain
// sandbox requires it: ProtectControlGroups=yes breaks
// unshare(CLONE_NEWCGROUP) and PrivateTmp=yes breaks the pivot_root mount
// layout (M0-08). ReadWritePaths covers both the sandbox data under
// <localstatedir>/sandstorm and the runtime temp directory <tempdir>.
//
// NoNewPrivileges is intentionally not set: the sandbox launcher relies on its
// file capabilities (cap_sys_admin,cap_net_admin,cap_mknod+ep) for namespace,
// mount and cgroup setup and for the --assign-project disk-quota helper, and
// the kernel ignores file capabilities on exec when that directive is enabled.
// The launcher itself sets PR_SET_NO_NEW_PRIVS inside the grain sandbox.
//
// ExecStart is <bindir>/tempest, which is the stable symlink
// ../latest/tempest; the updater swaps the "latest" symlink and the unit needs
// no change.
//
// Delegate=yes plus DelegateSubgroup=supervisor delegates the unit's own
// cgroup to the service user and places the server in a child subgroup, so
// the unit cgroup itself has no processes and can enable the cpu/memory/pids
// controllers for per-grain child cgroups. The server derives that base
// cgroup from /proc/self/cgroup at startup (internal/server/cgroup), so the
// systemd unit remains in control of the service's cgroup and KillMode etc.
// DelegateSubgroup requires systemd 254 or newer.
func ServiceUnitTemplate() string {
	return `[Unit]
Description=Tempest
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=@USER@
Group=@GROUP@
EnvironmentFile=-@ENVFILE@
ExecStart=@BINDIR@/tempest
Delegate=yes
DelegateSubgroup=supervisor
Restart=on-failure
RestartSec=2
LimitNOFILE=65536

# Hardening. ProtectControlGroups and PrivateTmp must stay disabled:
# the sandbox needs a cgroup namespace and its own pivot_root mounts.
# NoNewPrivileges is intentionally not set: the kernel ignores the sandbox
# launcher's file capabilities on exec when that directive is enabled, and the
# launcher needs them for namespaces/mounts/cgroups and disk quotas. It sets
# PR_SET_NO_NEW_PRIVS itself inside the grain sandbox.
PrivateTmp=no
ProtectSystem=strict
ReadWritePaths=@LOCALSTATEDIR@/sandstorm @TEMPDIR@
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=no
RestrictSUIDSGID=yes

[Install]
WantedBy=multi-user.target
`
}

// RenderServiceUnit replaces the placeholders in tmpl with cfg's values.
func RenderServiceUnit(tmpl string, cfg ServiceConfig) string {
	r := strings.NewReplacer(
		"@USER@", cfg.User,
		"@GROUP@", cfg.Group,
		"@ENVFILE@", cfg.EnvFile,
		"@BINDIR@", cfg.Bindir,
		"@LOCALSTATEDIR@", cfg.Localstatedir,
		"@TEMPDIR@", cfg.TempDir,
	)
	return r.Replace(tmpl)
}

// EnvExampleTemplate converts a shell env file (env.sh.example) into a
// systemd EnvironmentFile example whose configured path is the placeholder
// @ENVFILE@ (replaced by RenderEnvExample at install time). systemd's parser
// is not a shell: it takes KEY=VALUE lines, does not accept "export", and does
// not interpolate.
func EnvExampleTemplate(src string) string {
	return systemdEnvExample("@ENVFILE@", src)
}

// RenderEnvExample substitutes the target environment-file path into the
// bundle's env example template.
func RenderEnvExample(tmpl, envFile string) string {
	return strings.ReplaceAll(tmpl, "@ENVFILE@", envFile)
}

// SystemdEnvExample is the historical helper used by `make install`; it
// renders the example for one concrete env file path.
func SystemdEnvExample(envFile, src string) string {
	return systemdEnvExample(envFile, src)
}

func systemdEnvExample(envFile, src string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `# Tempest environment file for systemd's EnvironmentFile=.
# This is NOT a shell script: write one KEY=VALUE per line, do not use
# "export", and do not rely on shell interpolation ($VAR is not expanded).
# systemd treats double-quoted values specially; single quotes are literal.
# Copy this file to %s and edit it. It is optional (the unit uses
# EnvironmentFile=-%s).
`, envFile, envFile)
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "export ") {
			line = strings.TrimPrefix(trimmed, "export ")
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}
