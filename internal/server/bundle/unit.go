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
	// LogFile is the bounded server log file used by the non-systemd service
	// templates (sysvinit and OpenRC). systemd services log to the journal.
	LogFile string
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
		"@LOGFILE@", cfg.LogFile,
	)
	return r.Replace(tmpl)
}

// SysvinitScriptTemplate returns an LSB-compatible sysvinit script for the
// server. It runs as the unprivileged service user with the stable
// <bindir>/tempest symlink (the versioned release layout), sources the
// environment file, and appends stdout/stderr to @LOGFILE@ through
// start-stop-daemon's --output option.
//
// It is deliberately not a systemd unit: there is no Delegate= equivalent, so
// the launcher relies on its file capabilities and the server logs that cgroup
// delegation is unavailable and grains run without resource limits.
func SysvinitScriptTemplate() string {
	return `#!/bin/sh
### BEGIN INIT INFO
# Provides:          tempest
# Required-Start:    $network $remote_fs $syslog
# Required-Stop:     $network $remote_fs $syslog
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: Tempest server
# Description:       Self-hosted web application platform.
### END INIT INFO

# The sandbox launcher keeps its file capabilities
# (cap_sys_admin,cap_net_admin,cap_mknod+ep); do not disable them.
# Without systemd cgroup delegation grains run without resource limits.

NAME=tempest
DAEMON=@BINDIR@/tempest
USER=@USER@
GROUP=@GROUP@
PIDFILE=/run/tempest.pid
ENVFILE=@ENVFILE@
LOGFILE=@LOGFILE@

. /lib/lsb/init-functions

load_env() {
	if [ -f "$ENVFILE" ]; then
		set -a
		. "$ENVFILE"
		set +a
	fi
}

prepare_log() {
	mkdir -p "$(dirname "$LOGFILE")"
	touch "$LOGFILE"
	chown "$USER:$GROUP" "$LOGFILE" 2>/dev/null || true
}

case "$1" in
	start)
		log_daemon_msg "Starting $NAME" "$NAME"
		load_env
		prepare_log
		start-stop-daemon --start --quiet --background --make-pidfile \
			--pidfile "$PIDFILE" --chuid "$USER:$GROUP" \
			--output "$LOGFILE" --exec "$DAEMON" -- serve
		log_end_msg $?
		;;
	stop)
		log_daemon_msg "Stopping $NAME" "$NAME"
		start-stop-daemon --stop --quiet --retry=TERM/30/KILL/5 \
			--pidfile "$PIDFILE" --exec "$DAEMON"
		rc=$?
		rm -f "$PIDFILE"
		log_end_msg $rc
		;;
	restart|force-reload)
		"$0" stop
		"$0" start
		;;
	status)
		if [ -f "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
			echo "$NAME is running"
			exit 0
		fi
		echo "$NAME is not running"
		exit 3
		;;
	*)
		echo "Usage: $0 {start|stop|restart|status}" >&2
		exit 2
		;;
esac

exit 0
`
}

// RenderSysvinitScript substitutes cfg into SysvinitScriptTemplate.
func RenderSysvinitScript(tmpl string, cfg ServiceConfig) string {
	return RenderServiceUnit(tmpl, cfg)
}

// OpenRCServiceTemplate returns an OpenRC service script for the server. It
// runs as the unprivileged service user through the stable
// <bindir>/tempest symlink and writes stdout/stderr to @LOGFILE@. The same
// file-capability and missing-cgroup-delegation caveats as the sysvinit
// script apply.
func OpenRCServiceTemplate() string {
	return `#!/sbin/openrc-run
# The sandbox launcher keeps its file capabilities
# (cap_sys_admin,cap_net_admin,cap_mknod+ep); do not disable them.
# Without systemd cgroup delegation grains run without resource limits.

name="tempest"
description="Tempest server"
command="@BINDIR@/tempest"
command_args="serve"
command_user="@USER@:@GROUP@"
command_background="yes"
pidfile="/run/tempest.pid"
output_log="@LOGFILE@"
error_log="@LOGFILE@"
directory="/"
env_file="@ENVFILE@"

depend() {
	need net
	after firewall
}
`
}

// RenderOpenRCService substitutes cfg into OpenRCServiceTemplate.
func RenderOpenRCService(tmpl string, cfg ServiceConfig) string {
	return RenderServiceUnit(tmpl, cfg)
}

// ServiceTemplate returns the raw template for kind ("systemd", "sysvinit" or
// "openrc").
func ServiceTemplate(kind string) (string, bool) {
	switch kind {
	case "systemd":
		return ServiceUnitTemplate(), true
	case "sysvinit":
		return SysvinitScriptTemplate(), true
	case "openrc":
		return OpenRCServiceTemplate(), true
	default:
		return "", false
	}
}

// RenderServiceTemplate renders the named template for cfg.
func RenderServiceTemplate(kind string, cfg ServiceConfig) (string, bool) {
	tmpl, ok := ServiceTemplate(kind)
	if !ok {
		return "", false
	}
	return RenderServiceUnit(tmpl, cfg), true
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
