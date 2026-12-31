/* This program is responsible for actually setting up the grain sandbox.
 * Tempest invokes it as:
 *
 * tempest-sandbox-launcher <package-id> <grain-id> <memory-max> <cpu-max> <pids-max> [ args... ]
 *
 * It also has a one-shot helper mode (M6-05b) used for disk quotas:
 *
 * tempest-sandbox-launcher --assign-project <dir> <project-id> <quota-bytes|max> [--recursive]
 *
 * which assigns the filesystem project quota id (with the project-inherit
 * flag) to a grain's sandbox directory, optionally tags every existing entry
 * recursively, and sets the project's hard disk quota. The server runs
 * unprivileged, so the privileged project-quota syscalls live here where the
 * launcher's file capabilities (CAP_SYS_ADMIN) apply.
 *
 * It configures a sandbox using the directories for that package & grain, and
 * then inovkes execveat() to start the `tempest-grain-agent` executable, passing
 * any additional arguments. The grain agent then takes over starting up and
 * interfacing with the grain proper.
 *
 * The three limit arguments (M6-05a) are the effective cgroup v2 limits for
 * this grain: memory.max (bytes or "max"), cpu.max ("<quota> <period>" or
 * "max"), and pids.max (count or "max"). They are passed as argv rather than
 * environment because the grain agent is exec'd with an empty environment.
 * They are consumed by the launcher and not passed on to the agent.
 *
 * The grain will be given access to stdout, stderr. and file descriptor #3 (used
 * as a Cap'n Proto RPC socket). The (external) pid for root of the grain's pid
 * namespace is printed to file descriptor #4, which is then closed; the caller should
 * send SIGKILL to this process to stop the grain, then wait on the sandbox launcher.
 *
 * Exit status:
 *
 *   0  The sandbox's init was terminated by a signal (for example the
 *      supervisor's Kill sends SIGKILL to the reported pid). This is the
 *      normal stop path and is not a failure.
 *   1  The launcher failed to set up the sandbox or to wait for its child;
 *      the reason is printed to stderr. Fatal.
 *   2  The grain agent exited (normally or by crashing): the sandbox's init
 *      reaps the agent and always exits 2, and the launcher propagates that
 *      status. tempest treats this as a grain exit, not a launcher failure.
 *   2  In the --assign-project helper mode, 2 is a usage error (1 is a
 *      syscall failure and 0 is success).
 *
 * The launcher deliberately never calls setuid()/setgid(): it is started by
 * the server, which already runs as the unprivileged sandstorm user. The
 * launcher's file capabilities (cap_sys_admin, cap_net_admin, cap_mknod) are
 * only for sandbox setup and are dropped before exec'ing the agent, and the
 * agent sees whatever uid/gid the server has. Running the server as root
 * would give every grain root inside its namespace; see doc/hardening.md.
 *
 * This program is written in C, rather than Go, because:
 *
 * 1. There have historically been many bugs and gotchas around multi-threaded
 *    programs that drop elevated privileges, and there is no such thing as a
 *    single-threaded Go program.
 * 2. More broadly, this is an area of the code where we aren't really processing
 *    user input, and we are more concerned with polluting the sandbox with ambient
 *    state from the operating system -- so it is better to not have a complex language
 *    runtime underneath us.
 */
#define _GNU_SOURCE

#include "config.h"

/* bool */
#include <stdbool.h>

#include <sys/syscall.h>

/* unshare */
#include <sched.h>

/* misc networking stuff: */
#include <arpa/inet.h>
#include <sys/socket.h>
#include <linux/sockios.h>
#include <net/if.h>

/* errno */
#include <errno.h>

/* sigprocmask, sigfillset */
#include <signal.h>

/* mount */
#include <sys/mount.h>

/* makedev (for use with mknod) */
#include <sys/sysmacros.h>

/* exit */
#include <stdlib.h>

/* fprintf, stderr, perror */
#include <stdio.h>

/* strlen */
#include <string.h>

/* isxdigit */
#include <ctype.h>

/* mknod, open, fork, waitpid, fexecve */
#include <sys/types.h>
#include <sys/wait.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <fcntl.h>
#include <unistd.h>

/* setrlimit and such: */
#include <sys/resource.h>

/* prctl and associated constants */
#include <sys/prctl.h>

/* PATH_MAX */
#include <limits.h>

/* struct sock_fprog/sock_filter */
#include <linux/filter.h>

/* struct __user_cap_header_struct/capset */
#include <linux/capability.h>

#include <linux/ipv6.h>

#include <linux/seccomp.h>

/* M6-05b disk-quota helper mode: project ids, quota limits */
#include <dirent.h>
#include <stdint.h>
#include <sys/ioctl.h>
#include <linux/fs.h>
#include <sys/quota.h>

/* The launcher has no architecture-specific assembly: it uses the kernel's
   syscall ABI only through <sys/syscall.h> and libc wrappers, and the seccomp
   policy offsets assume little-endian struct seccomp_data. Fail at compile
   time rather than producing a launcher whose filter or constants do not
   match the host. */
#if !defined(__x86_64__) && !defined(__aarch64__)
#error "tempest-sandbox-launcher supports x86_64 and aarch64 Linux only"
#endif
#if defined(__BYTE_ORDER__) && defined(__ORDER_LITTLE_ENDIAN__) && \
    __BYTE_ORDER__ != __ORDER_LITTLE_ENDIAN__
#error "tempest-sandbox-launcher assumes a little-endian architecture"
#endif

#define SANDSTORM_STATE   LOCALSTATEDIR "/sandstorm"
#define TEMPEST_LATEST    PREFIX       "/latest"

#define IMAGE_DIR     SANDSTORM_STATE   "/apps"
#define SANDBOX_DIR   SANDSTORM_STATE   "/grains"
#define AGENT_PATH    TEMPEST_LATEST    "/tempest-grain-agent"
#define CHROOT_MNT    SANDSTORM_STATE   "/mnt"

#define PKG_ID_SIZE 32
#define GRAIN_ID_SIZE 22

/* Fallback when the server does not pass TEMPEST_CGROUP_BASE and we are not in
   a systemd-delegated cgroup (M6-05a). Must match defaultBasePath in
   internal/server/cgroup/cgroup.go. */
#define CGROUP_BASE_DEFAULT "/sys/fs/cgroup/tempest"
/* Must match cgroup.DelegateSubgroup (systemd unit's DelegateSubgroup=). */
#define CGROUP_DELEGATE_SUBGROUP "supervisor"

#define REQUIRE(condition) \
	if (!(condition)) do { \
		panic(__FILE__, __LINE__, #condition); \
	} while(0)

void panic(const char *file, int line, const char *check) {
	if(errno != 0) {
		perror("ERRNO: ");
	}
	fprintf(stderr, "FATAL: %s line %d: REQUIRE(%s) failed\n", file, line, check);
	exit(1);
}

void require_valid_pkg_id(const char *str) {
	REQUIRE(strlen(str) == PKG_ID_SIZE);
	while(*str) {
		REQUIRE(isxdigit(*str));
		str++;
	}
}

void require_valid_grain_id(const char *str) {
	REQUIRE(strlen(str) == GRAIN_ID_SIZE);
	while(*str) {
		/* grain IDs must be url-encoded base64: */
		REQUIRE(
			isalpha(*str) ||
			isdigit(*str) ||
			*str == '-' ||
			*str == '_'
		);
		str++;
	}
}

static bool digits_only(const char *str) {
	if (*str == '\0') {
		return false;
	}
	while (*str) {
		REQUIRE(isdigit((unsigned char)*str));
		str++;
	}
	return true;
}

static bool positive_number(const char *str) {
	if (!digits_only(str)) {
		return false;
	}
	return strtoull(str, NULL, 10) > 0;
}

/* Accepts a positive byte count or "max". */
static void require_valid_memory_max(const char *str) {
	REQUIRE(strcmp(str, "max") == 0 || positive_number(str));
}

/* Accepts a positive count or "max". */
static void require_valid_pids_max(const char *str) {
	REQUIRE(strcmp(str, "max") == 0 || positive_number(str));
}

/* Accepts "max", "max <period>", or "<quota> <period>". */
static void require_valid_cpu_max(const char *str) {
	if (strcmp(str, "max") == 0) {
		return;
	}
	char buf[64];
	REQUIRE(strlen(str) < sizeof(buf));
	strcpy(buf, str);
	char *space = strchr(buf, ' ');
	REQUIRE(space != NULL);
	*space = '\0';
	const char *quota = buf;
	const char *period = space + 1;
	REQUIRE(strchr(period, ' ') == NULL);
	REQUIRE(strcmp(quota, "max") == 0 || positive_number(quota));
	REQUIRE(positive_number(period));
}

static int write_cgroup_file(const char *path, const char *value) {
	int fd = open(path, O_WRONLY | O_CLOEXEC);
	if (fd < 0) {
		return -1;
	}
	size_t len = strlen(value);
	ssize_t n = write(fd, value, len);
	int saved_errno = errno;
	if (close(fd) != 0 && n >= 0) {
		n = -1;
	}
	errno = saved_errno;
	if (n < 0 || (size_t)n != len) {
		if (n >= 0) {
			errno = EIO;
		}
		return -1;
	}
	return 0;
}

/*
 * Resolve the parent cgroup for per-grain cgroups. The server passes its own
 * effective base in TEMPEST_CGROUP_BASE (normally the systemd-delegated unit
 * cgroup, e.g. /sys/fs/cgroup/system.slice/tempest.service, with the server in
 * its /supervisor subgroup). If the environment variable is absent (direct
 * invocation in tests), derive the parent of our own /supervisor cgroup from
 * /proc/self/cgroup, falling back to the legacy fixed path.
 */
static void resolve_cgroup_base(char *buf, size_t len) {
	const char *env = getenv("TEMPEST_CGROUP_BASE");
	if (env != NULL && env[0] == '/' && strlen(env) < len && strstr(env, "..") == NULL) {
		snprintf(buf, len, "%s", env);
		return;
	}
	FILE *f = fopen("/proc/self/cgroup", "r");
	if (f != NULL) {
		char line[PATH_MAX];
		while (fgets(line, sizeof(line), f) != NULL) {
			if (strncmp(line, "0::/", 4) != 0) {
				continue;
			}
			char *cpath = line + 3;
			char *nl = strpbrk(cpath, "\r\n");
			if (nl != NULL) {
				*nl = '\0';
			}
			static const char suffix[] = "/" CGROUP_DELEGATE_SUBGROUP;
			size_t plen = strlen(cpath);
			size_t slen = strlen(suffix);
			if (plen > slen && strcmp(cpath + plen - slen, suffix) == 0) {
				size_t base_len = plen - slen;
				if (base_len > 0 && strlen("/sys/fs/cgroup") + base_len < len) {
					snprintf(buf, len, "/sys/fs/cgroup%.*s", (int)base_len, cpath);
					fclose(f);
					return;
				}
			}
			break;
		}
		fclose(f);
	}
	snprintf(buf, len, "%s", CGROUP_BASE_DEFAULT);
}

/*
 * Create <base>/<grain-id>, apply the memory, CPU and PID limits and the OOM
 * policy, and move this process into it. This must run before capset() drops
 * the launcher's capabilities and before exec'ing the grain.
 *
 * R6: when cgroup v2 is unavailable or setup fails for any reason, log one
 * warning and continue without limits rather than refusing to start the grain.
 */
static void setup_cgroups(const char *grain_id, const char *memory_max,
		const char *cpu_max, const char *pids_max) {
	char base[PATH_MAX];
	char dir[PATH_MAX];
	char path[PATH_MAX + 64];
	struct stat st;

	if (stat("/sys/fs/cgroup/cgroup.controllers", &st) != 0) {
		fprintf(stderr, "tempest-sandbox-launcher: cgroup v2 is unavailable; "
				"starting grain without resource limits\n");
		return;
	}

	resolve_cgroup_base(base, sizeof(base));
	if (mkdir(base, 0755) != 0 && errno != EEXIST) {
		fprintf(stderr, "tempest-sandbox-launcher: cgroup v2 setup failed "
				"(creating %s: %s); starting grain without resource limits\n",
				base, strerror(errno));
		return;
	}
	int dir_len = snprintf(dir, sizeof(dir), "%s/%s", base, grain_id);
	if (dir_len < 0 || (size_t)dir_len >= sizeof(dir)) {
		fprintf(stderr, "tempest-sandbox-launcher: cgroup v2 setup failed "
				"(cgroup path too long); starting grain without resource limits\n");
		return;
	}
	if (mkdir(dir, 0755) != 0 && errno != EEXIST) {
		fprintf(stderr, "tempest-sandbox-launcher: cgroup v2 setup failed "
				"(creating %s: %s); starting grain without resource limits\n",
				dir, strerror(errno));
		return;
	}

	const struct {
		const char *name;
		const char *value;
	} writes[] = {
		{"memory.max", memory_max},
		{"cpu.max", cpu_max},
		{"pids.max", pids_max},
		{"memory.oom.group", "1"},
		{"cgroup.procs", "0"},
	};
	for (size_t i = 0; i < sizeof(writes) / sizeof(writes[0]); i++) {
		snprintf(path, sizeof(path), "%s/%s", dir, writes[i].name);
		if (write_cgroup_file(path, writes[i].value) != 0) {
			int saved_errno = errno;
			/* The process has not been moved yet, so the directory we
			   created is empty and can be removed; best effort. */
			if (strcmp(writes[i].name, "cgroup.procs") != 0) {
				rmdir(dir);
			}
			fprintf(stderr, "tempest-sandbox-launcher: cgroup v2 setup failed "
					"(writing %s: %s); starting grain without resource limits\n",
					path, strerror(saved_errno));
			return;
		}
	}
}

static struct sock_filter seccomp_filter[] = {
#include "bpf_filter.h"
};

/* Write pid to the supervisor's pid fd (fd 4) and close it on every path.
   fdopen takes ownership of fd; if it fails the descriptor is still open and
   must be closed here. Returns 0 on success, -1 on failure. */
static int report_grain_pid(int fd, pid_t pid) {
	FILE *f = fdopen(fd, "w");
	if (f == NULL) {
		close(fd);
		return -1;
	}
	int ok = 1;
	if (fprintf(f, "%d", pid) < 0) {
		ok = 0;
	}
	if (fflush(f) != 0) {
		ok = 0;
	}
	if (fclose(f) != 0) {
		ok = 0;
	}
	return ok ? 0 : -1;
}

static struct sock_fprog seccomp_fprog = (struct sock_fprog) {
	.len = sizeof seccomp_filter / sizeof seccomp_filter[0],
	.filter = &seccomp_filter[0],
};

/* Open the grain agent executable (M5-05b). The flat release layout keeps the
 * launcher and the agent in the same directory (<prefix>/tempest-<version>/),
 * so prefer the sibling of our own executable; fall back to the latest release
 * symlink. */
static int open_agent(void) {
	char path[PATH_MAX];
	ssize_t n = readlink("/proc/self/exe", path, sizeof(path) - 1);
	if (n > 0) {
		path[n] = '\0';
		char *slash = strrchr(path, '/');
		if (slash != NULL) {
			const char *name = "tempest-grain-agent";
			if ((size_t)(slash - path) + 1 + strlen(name) + 1 <= sizeof(path)) {
				strcpy(slash + 1, name);
				int fd = open(path, O_RDONLY);
				if (fd >= 0)
					return fd;
			}
		}
	}
	return open(AGENT_PATH, O_RDONLY);
}

/* ---- M6-05b disk-quota helper mode --------------------------------------
 *
 * `--assign-project <dir> <project-id> <quota-bytes|max> [--recursive]`
 * assigns a project quota id to the grain's sandbox directory and sets the
 * project's hard disk quota. It runs as a one-shot command, before any
 * namespace or capability changes, because the server itself runs
 * unprivileged and only this binary has CAP_SYS_ADMIN from its file
 * capabilities. Exit status: 0 on success, 1 on a syscall failure, 2 on a
 * usage error.
 */

#define QUOTA_BLOCK_BYTES 1024

static bool parse_u32(const char *s, uint32_t *out) {
	char *end = NULL;
	errno = 0;
	unsigned long v = strtoul(s, &end, 10);
	if (errno != 0 || end == s || *end != '\0' || v > UINT32_MAX)
		return false;
	*out = (uint32_t)v;
	return true;
}

static bool parse_u64(const char *s, uint64_t *out) {
	char *end = NULL;
	errno = 0;
	unsigned long long v = strtoull(s, &end, 10);
	if (errno != 0 || end == s || *end != '\0')
		return false;
	*out = (uint64_t)v;
	return true;
}

/* set_project_id gives path the project id projid. For a directory it also
   sets FS_XFLAG_PROJINHERIT so entries created inside inherit the project. */
static int set_project_id(const char *path, uint32_t projid, bool is_dir) {
	int flags = O_RDONLY | O_CLOEXEC | O_NOFOLLOW;
	if (is_dir)
		flags |= O_DIRECTORY;
	int fd = open(path, flags);
	if (fd < 0) {
		fprintf(stderr, "assign-project: open %s: %s\n", path, strerror(errno));
		return -1;
	}
	struct fsxattr attr;
	memset(&attr, 0, sizeof(attr));
	if (ioctl(fd, FS_IOC_FSGETXATTR, &attr) < 0) {
		fprintf(stderr, "assign-project: FS_IOC_FSGETXATTR %s: %s\n", path, strerror(errno));
		close(fd);
		return -1;
	}
	attr.fsx_projid = projid;
	if (is_dir)
		attr.fsx_xflags |= FS_XFLAG_PROJINHERIT;
	if (ioctl(fd, FS_IOC_FSSETXATTR, &attr) < 0) {
		fprintf(stderr, "assign-project: FS_IOC_FSSETXATTR %s: %s\n", path, strerror(errno));
		close(fd);
		return -1;
	}
	close(fd);
	return 0;
}

/* set_project_id_tree tags dir and every existing regular file and directory
   beneath it. Symlinks are left alone: the project id of a link's target
   belongs to wherever that target lives. */
static int set_project_id_tree(const char *dir, uint32_t projid) {
	int rc = 0;
	if (set_project_id(dir, projid, true) < 0)
		return -1;
	DIR *d = opendir(dir);
	if (d == NULL) {
		fprintf(stderr, "assign-project: opendir %s: %s\n", dir, strerror(errno));
		return -1;
	}
	struct dirent *ent;
	while ((ent = readdir(d)) != NULL) {
		if (strcmp(ent->d_name, ".") == 0 || strcmp(ent->d_name, "..") == 0)
			continue;
		char child[PATH_MAX];
		int n = snprintf(child, sizeof(child), "%s/%s", dir, ent->d_name);
		if (n < 0 || (size_t)n >= sizeof(child)) {
			fprintf(stderr, "assign-project: path too long under %s\n", dir);
			rc = -1;
			continue;
		}
		struct stat st;
		if (lstat(child, &st) < 0) {
			fprintf(stderr, "assign-project: lstat %s: %s\n", child, strerror(errno));
			rc = -1;
			continue;
		}
		if (S_ISLNK(st.st_mode))
			continue;
		if (S_ISDIR(st.st_mode)) {
			if (set_project_id_tree(child, projid) < 0)
				rc = -1;
		} else if (S_ISREG(st.st_mode)) {
			if (set_project_id(child, projid, false) < 0)
				rc = -1;
		}
	}
	closedir(d);
	return rc;
}

/* set_project_quota sets the project's hard (and soft = same) block limit in
   1 KiB quota blocks; "max" stores 0, which means unlimited. quotactl_fd
   takes an open fd on the filesystem, so no device path lookup is needed. */
static int set_project_quota(const char *dir, uint32_t projid, bool unlimited, uint64_t limit_bytes) {
#ifdef SYS_quotactl_fd
	int fd = open(dir, O_RDONLY | O_DIRECTORY | O_CLOEXEC);
	if (fd < 0) {
		fprintf(stderr, "assign-project: open %s: %s\n", dir, strerror(errno));
		return -1;
	}
	struct dqblk dq;
	memset(&dq, 0, sizeof(dq));
	uint64_t blocks = 0;
	if (!unlimited)
		blocks = (limit_bytes + QUOTA_BLOCK_BYTES - 1) / QUOTA_BLOCK_BYTES;
	dq.dqb_bhardlimit = blocks;
	dq.dqb_bsoftlimit = blocks;
	dq.dqb_ihardlimit = 0;
	dq.dqb_isoftlimit = 0;
	dq.dqb_valid = QIF_ALL;
	long r = syscall(SYS_quotactl_fd, fd, QCMD(Q_SETQUOTA, PRJQUOTA), projid, &dq);
	if (r < 0) {
		fprintf(stderr, "assign-project: setting quota for project %u on %s: %s\n",
			projid, dir, strerror(errno));
		close(fd);
		return -1;
	}
	close(fd);
	return 0;
#else
	(void)dir;
	(void)projid;
	(void)unlimited;
	(void)limit_bytes;
	fprintf(stderr, "assign-project: quotactl_fd is unavailable on this host\n");
	return -1;
#endif
}

static int assign_project_main(int argc, char **argv) {
	if (argc < 5) {
		fprintf(stderr,
			"usage: tempest-sandbox-launcher --assign-project <dir> <project-id> <quota-bytes|max> [--recursive]\n");
		return 2;
	}
	const char *dir = argv[2];
	uint32_t projid = 0;
	if (!parse_u32(argv[3], &projid) || projid == 0) {
		fprintf(stderr, "assign-project: invalid project id %s (must be a positive integer)\n",
			argv[3]);
		return 2;
	}
	bool unlimited = strcmp(argv[4], "max") == 0;
	uint64_t limit_bytes = 0;
	if (!unlimited && (!parse_u64(argv[4], &limit_bytes) || limit_bytes == 0)) {
		fprintf(stderr, "assign-project: invalid quota %s (bytes > 0 or \"max\")\n",
			argv[4]);
		return 2;
	}
	bool recursive = false;
	for (int i = 5; i < argc; i++) {
		if (strcmp(argv[i], "--recursive") == 0) {
			recursive = true;
		} else {
			fprintf(stderr, "assign-project: unknown argument %s\n", argv[i]);
			return 2;
		}
	}
	struct stat st;
	if (stat(dir, &st) < 0) {
		fprintf(stderr, "assign-project: stat %s: %s\n", dir, strerror(errno));
		return 1;
	}
	if (!S_ISDIR(st.st_mode)) {
		fprintf(stderr, "assign-project: %s is not a directory\n", dir);
		return 2;
	}
	int rc = recursive ? set_project_id_tree(dir, projid) : set_project_id(dir, projid, true);
	if (rc < 0)
		return 1;
	if (set_project_quota(dir, projid, unlimited, limit_bytes) < 0)
		return 1;
	return 0;
}

int main(int argc, char **argv) {
	if (argc >= 2 && strcmp(argv[1], "--assign-project") == 0)
		return assign_project_main(argc, argv);
	REQUIRE(argc >= 6);
	require_valid_pkg_id(argv[1]);
	require_valid_grain_id(argv[2]);
	require_valid_memory_max(argv[3]);
	require_valid_cpu_max(argv[4]);
	require_valid_pids_max(argv[5]);

	const char *image_id = argv[1];
	const char *sandbox_id = argv[2];
	const char *memory_max = argv[3];
	const char *cpu_max = argv[4];
	const char *pids_max = argv[5];

	/* Get an fd for the agent executable, which we'll execveat() once we're in the sandbox. */
	int agent_fd = open_agent();
	REQUIRE(agent_fd >= 0);

	/* Set it to close-on-exec, so we don't leak the fd into the sandbox. */
	REQUIRE(fcntl(agent_fd, F_SETFD, fcntl(agent_fd, F_GETFD) | FD_CLOEXEC) != -1);

	/* Set limits on the number of open file descriptors. */
	struct rlimit limit = (struct rlimit) {
		.rlim_cur = 1024,
		.rlim_max = 4096,
	};
	REQUIRE(setrlimit(RLIMIT_NOFILE, &limit) == 0);

	/* Unshare basically all of the namespaces. We leave out user namespaces, since they
	   aren't universally supported. */

	/* Resource cleanup: there is nothing explicit to do for any of these.
	   - files/fs: CLONE_FILES and CLONE_FS are unshared from the server's
	     process; the launcher's own descriptors are closed before exec.
	   - cgroup: the supervisor in internal/server/container removes
	     <base>/<grain-id> after the launcher exits
	     (container.reportCgroupExit); setup_cgroups removes the directory
	     itself if it fails partway through.
	   - ipc/net/uts/sysvsem: kernel objects in these namespaces are
	     destroyed when the last process in the namespace exits.
	   - pid: the sandbox's init reaps every descendant; the namespace is
	     destroyed when init exits.
	   - mount: the old root is detached by umount2(MNT_DETACH) after
	     pivot_root below, and the mount namespace dies with the grain. */
	REQUIRE(unshare(
		CLONE_NEWNS |
		CLONE_FILES |
		CLONE_FS |
		CLONE_NEWIPC |
		CLONE_NEWNET |
		CLONE_NEWPID |
		CLONE_NEWUTS |
		CLONE_SYSVSEM) == 0);

	/* Set up the grain's cgroup v2 subtree and move into it (M6-05a). This
	   runs before CLONE_NEWCGROUP is unshared: cgroup namespace paths are
	   rooted at the caller's current cgroup, so creating <base>/<id> after
	   unsharing CLONE_NEWCGROUP would place it inside the grain's own
	   subtree and the Go supervisor could not find it at the host path. It
	   also runs before the capset() near the end of main() drops the
	   capabilities needed to create and populate it. If cgroup v2 is
	   unavailable it logs one warning and leaves the grain unlimited (R6). */
	setup_cgroups(sandbox_id, memory_max, cpu_max, pids_max);

	/* Now enter the new cgroup namespace rooted at the grain's own cgroup,
	   so the app sees its cgroup as /sys/fs/cgroup. */
	REQUIRE(unshare(CLONE_NEWCGROUP) == 0);

	/* No, really, unshare the mounts. See the "SHARED SUBTREES" section of mount_namespaces(7)
	   for details. */
	REQUIRE(mount("", "/", "", MS_REC|MS_PRIVATE, "") == 0);

	/* Set up a loopback interface in the new network namespace.  We assign
	   both IPv4 and IPv6 loopback addresses: existing Sandstorm apps and
	   sandstorm-http-bridge hardcode 127.0.0.1, while IPv6-aware runtimes
	   may expect ::1. */
	{
		/* Socket to make ioctls: */
		int sockfd = socket(AF_INET, SOCK_DGRAM, IPPROTO_IP);
		REQUIRE(sockfd >= 0);

		/* Set the address of "lo": */
		struct ifreq ifr;
		memset(&ifr, 0, sizeof ifr);
		strcpy(ifr.ifr_ifrn.ifrn_name, "lo");
		struct sockaddr_in *addr = (struct sockaddr_in *)(&ifr.ifr_ifru.ifru_addr);
		addr->sin_family = AF_INET;
		addr->sin_addr.s_addr = htonl(0x7f000001); /* 127.0.0.1 */
		REQUIRE(ioctl(sockfd, SIOCSIFADDR, &ifr) >= 0);

		/* ...and set flags to enable it: */
		memset(&ifr.ifr_ifru, 0, sizeof ifr.ifr_ifru);
		ifr.ifr_ifru.ifru_flags = IFF_LOOPBACK | IFF_UP | IFF_RUNNING;
		REQUIRE(ioctl(sockfd, SIOCSIFFLAGS, &ifr) >= 0);

		close(sockfd);
	}

	/* Assign ::1/128 to lo as well.  This needs a separate AF_INET6 socket
	   and struct in6_ifreq; the ioctl interface is not shared with IPv4. */
	{
		/* Protocol 0, not IPPROTO_IPV6: the latter is not a socket
		   protocol, and socket() rejects it with EPROTONOSUPPORT. */
		int sockfd = socket(AF_INET6, SOCK_DGRAM, 0);
		REQUIRE(sockfd >= 0);

		unsigned int ifindex = if_nametoindex("lo");
		REQUIRE(ifindex != 0);

		struct in6_ifreq ifr6;
		memset(&ifr6, 0, sizeof ifr6);
		REQUIRE(inet_pton(AF_INET6, "::1", &ifr6.ifr6_addr) == 1);
		ifr6.ifr6_prefixlen = 128;
		ifr6.ifr6_ifindex = (int)ifindex;
		/* A fresh netns may already have ::1 on lo once the interface is
		   up; the goal is only that ::1 is assigned, so EEXIST is fine. */
		int ret = ioctl(sockfd, SIOCSIFADDR, &ifr6);
		REQUIRE(ret >= 0 || errno == EEXIST);

		close(sockfd);
	}

	/* Mount the image read only, then mount the sandbox's storage in the image's /var. */
	REQUIRE(chdir(IMAGE_DIR) == 0);
	REQUIRE(mount(image_id, CHROOT_MNT, "", MS_BIND, "") == 0);
	REQUIRE(mount("", CHROOT_MNT, "", MS_REMOUNT|MS_BIND|MS_RDONLY, "") == 0);
	REQUIRE(chdir(SANDBOX_DIR) == 0);
	REQUIRE(chdir(sandbox_id) == 0);
	REQUIRE(mount("sandbox", CHROOT_MNT "/var", "", MS_BIND, "") == 0);

	/* Bind-mount the host's cpuinfo. It's typical for runtime environments to inspect this. */
	REQUIRE(mount("/proc/cpuinfo", CHROOT_MNT "/proc/cpuinfo", "", MS_BIND, "") == 0);

	/* Supply a small /tmp. */
	REQUIRE(mount("none", CHROOT_MNT "/tmp", "tmpfs", MS_NODEV|MS_NOSUID, "size=16m") == 0);

	/* Set up /dev; a read-only tmpfs with a minimal set of devices. */
	REQUIRE(mount("none", CHROOT_MNT "/dev", "tmpfs", MS_NOSUID, "") == 0);
	REQUIRE(mknod(CHROOT_MNT "/dev/null",    S_IFCHR|0666, makedev(1, 3)) == 0);
	REQUIRE(mknod(CHROOT_MNT "/dev/zero",    S_IFCHR|0666, makedev(1, 5)) == 0);
	REQUIRE(mknod(CHROOT_MNT "/dev/random",  S_IFCHR|0666, makedev(1, 8)) == 0);
	REQUIRE(mknod(CHROOT_MNT "/dev/urandom", S_IFCHR|0666, makedev(1, 9)) == 0);
	REQUIRE(mount("", CHROOT_MNT "/dev", "", MS_REMOUNT|MS_RDONLY|MS_NOSUID, "") == 0);

	/* Close all file descriptors, except for:

	   - stdout & stderr -- these are logged by the supervisor.
	   - fd #3, which is the rpc socket
	   - fd #4, which we use later to log the grain's pid
	   - agent_fd, which we still need to pass to execveat when we're done. It's close-on-exec,
	     so this is fine.

	We don't check the errors here; on linux close() can't actually fail to close the file
	descriptor, and none of the other errors are relevant to us. */
	close(0);
	long max_fds = sysconf(_SC_OPEN_MAX);
	for(int i = 5; i < max_fds; i++) {
		if(i != agent_fd) {
			close(i);
		}
	}

	/* Drop all posix caps from the ambient set; we don't want any of this authority to be
	   inherited by the sandbox. */
	REQUIRE(prctl(PR_CAP_AMBIENT, PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0) == 0);

	REQUIRE(prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) == 0);


	/* Make sure we're inside the sandbox's root. */
	REQUIRE(chdir(CHROOT_MNT) == 0);

	/* We use pivot_root below to swap the grain's directory in for our new root directory.
	 * pivot_root(new, old) swaps the root mount out for the mount at `new`, and
	 * simultaneously mounts the old root at `old`. We provide CHROOT_MNT as both
	 * paths, which has the weird effect of making CHROOT_MNT our new root, but
	 * mounting the old root on top of it.
	 *
	 * I don't really know where else to put it; there's no obvious place it could
	 * go inside the grain's storage. But this has the unfortunate consequence that
	 * we can't just umount / to get rid of it. Instead, before pivoting we grab a
	 * reference to the old root, which we can use for the umount after it becomes
	 * unaddressable.
	 *
	 * N.B. I believe we should be able to make this work by using mount with MS_MOVE
	 * in flags, but I'm having trouble debugging that version and this is what the
	 * old sandstorm did, so let's just stick with it.
	 *
	 * Once we're in, we're in somewhat dangerous territory, since now the app
	 * controls our filesystem's contents. Accordingly, this as near to the end of
	 * the process as it can be. */
	int old_root = open("/", O_RDONLY | O_DIRECTORY | O_CLOEXEC);
	REQUIRE(old_root >= 0);
	REQUIRE(syscall(SYS_pivot_root, CHROOT_MNT, CHROOT_MNT) == 0);
	REQUIRE(fchdir(old_root) == 0);
	REQUIRE(umount2(".", MNT_DETACH) == 0);

	/* Now actually move into the new root and drop the reference: */
	REQUIRE(chdir("/") == 0);
	REQUIRE(close(old_root) == 0);

	/* Drop the capabilities we were started with. The agent this process
	   execs gets an empty set from execve anyway, but the forked child below
	   that stays behind as init only reaps and parks in wait(), so it must
	   not keep CAP_SYS_ADMIN/CAP_NET_ADMIN/CAP_MKNOD around for the sandbox to
	   signal. Nothing after this point needs any capability. This must happen
	   before the seccomp filter goes in: the filter answers capset() with
	   ENOSYS.

	   There is deliberately no setuid()/setgid() here or earlier: the
	   launcher is started by the unprivileged sandstorm server, so a grain
	   already runs as that user; the file capabilities are only needed for
	   namespace/mount/cgroup setup and are dropped here. glibc/libcap do not
	   expose capset() without libcap-dev, so use the raw syscall. */
	{
		struct __user_cap_header_struct cap_hdr = {
			.version = _LINUX_CAPABILITY_VERSION_3,
			.pid = 0,
		};
		struct __user_cap_data_struct cap_data[2] = {{0}};
		REQUIRE(syscall(SYS_capset, &cap_hdr, cap_data) == 0);
	}

	/* Install the seccomp filter: */
	REQUIRE(syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, 0, &seccomp_fprog) == 0);

	pid_t pid = fork();
	if (pid == -1) {
		/* The pid fd (#4) is still ours on this error path. */
		close(4);
		panic(__FILE__, __LINE__, "fork()");
	}
	if(pid != 0) {
		/* parent. First log the pid, so tempest knows who to kill: */
		if (report_grain_pid(4, pid) != 0) {
			/* The supervisor never learned which process to kill;
			   kill and reap the sandbox's init rather than leaving it
			   running detached. report_grain_pid already closed fd 4. */
			if (kill(pid, SIGKILL) != 0) {
				perror("kill sandbox init");
			}
			int abort_status;
			pid_t waited;
			do {
				waited = waitpid(pid, &abort_status, 0);
			} while (waited == -1 && errno == EINTR);
			return 1;
		}

		/* Close the remaining file descriptors. */
		close(1);
		close(2);
		close(3);
		close(agent_fd);

		/* Exit statuses are documented at the top of this file. Retry
		   waitpid on EINTR (a signal with a handler, e.g. from a process
		   supervisor, can interrupt it). */
		int wstatus;
		pid_t waited;
		do {
			waited = waitpid(pid, &wstatus, 0);
		} while (waited == -1 && errno == EINTR);
		if (waited == -1) {
			perror("waitpid");
			return 1;
		}
		if (WIFEXITED(wstatus)) {
			return WEXITSTATUS(wstatus);
		}
		if (WIFSIGNALED(wstatus)) {
			/* The normal Kill path: init was SIGKILLed. */
			return 0;
		}
		return 1;
	} else {
		/* child. We're now pid 1 in the new pid namespace. We'll fork again, execing the
		   agent in the child, and reaping processes in the parent. We can't have the
		   agent do this itself, since it's written in go and the runtime does weird
		   things with clone(). */
		REQUIRE(getpid() == 1);

		/* First, close fd #4; that's for the parent to use to log our external pid: */
		close(4);

		/* NOTE: This block is adapted from the code at http://ewontfix.com/14/. Which is
		   copyright (c) Rich Felker, 2014. The following (standard MIT) license applies:

		   Permission is hereby granted, free of charge, to any person obtaining a copy of
		   this software and associated documentation files (the "Software"), to deal in the
		   Software without restriction, including without limitation the rights to use,
		   copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the
		   Software, and to permit persons to whom the Software is furnished to do so,
		   subject to the following conditions:

		       The above copyright notice and this permission notice shall be included in
		       all copies or substantial portions of the Software.

		   THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
		   IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS
		   FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR
		   COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN
		   AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION
		   WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE. */

		/* First, make sure something like SIGCHLD doesn't kill us: */
		sigset_t set;
		int status;
		REQUIRE(sigfillset(&set) == 0);
		REQUIRE(sigprocmask(SIG_BLOCK, &set, 0) == 0);

		pid = fork();
		REQUIRE(pid >= 0);
		if(pid != 0) {
			/* We're the parent. First, close the remaining file descriptors: */
			close(1);
			close(2);
			close(3);
			close(agent_fd);

			/* ...and start acting like init and reap processes: */
			while(true) {
				pid_t reaped_pid = wait(&status);
				if(reaped_pid == -1 && errno == EINTR) {
					continue;
				}
				if(reaped_pid == pid) {
					/* The agent exited (normal exit or crash); stop.
					   Exit 2 is the documented "agent exited" status
					   that the launcher propagates to tempest; see the
					   exit-status comment at the top of this file. */
					exit(2);
				}
			}
		}

		/* We're the child. Reset the signal mask and launch the agent. */
		REQUIRE(sigprocmask(SIG_UNBLOCK, &set, 0) == 0);

		/* Put the agent in its own session: it has no controlling
		   terminal and cannot acquire one, and it is not in the
		   launcher's process group/session, so a terminal or session
		   signal aimed at the supervisor cannot reach the app. */
		REQUIRE(setsid() != -1);
		//REQUIRE(setpgid(0, 0) == 0);

		// Re-use the arguments in argv after the ones we used. Drop the three
		// cgroup limit arguments the launcher consumed, then swap out the
		// program name so the agent sees its own arguments unchanged.
		int extra_argc = argc - 6;
		argv[3] = "tempest-grain-agent";
		for (int i = 0; i < extra_argc; i++) {
			argv[4 + i] = argv[6 + i];
		}
		argv[4 + extra_argc] = NULL;
		char **const agent_argv = &argv[3];

		char *const agent_envp[] = {NULL};
		syscall(SYS_execveat, agent_fd, "", agent_argv, agent_envp, AT_EMPTY_PATH);

		/* Exec failed, bail out: */
		perror("execveat");
		return 1;
	}
}

/* vim: set ts=8 sw=8 tw=100 noet : */
