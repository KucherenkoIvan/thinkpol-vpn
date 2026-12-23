# A lab node: what a container would be, made of namespaces inside the hub.
# Run in the hub as: sh node.sh DIR CGROUP NAME MOUNTS SYSTEMD, which
# returns once the node waits, sealed off, for its networks; a line on
# DIR/go lets its main process start. DIR/pid is that process, as the hub
# knows it, and DIR/alive is locked while the node runs.
set -e
dir=$1 cgroup=$2 name=$3 mounts=$4 systemd=$5
if [ "$6" != inside ]; then
	mkdir -p "$dir/upper" "$dir/work" "$dir/root" "$cgroup"
	[ -p "$dir/go" ] || mkfifo "$dir/go" "$dir/ready"
	setsid flock "$dir/alive" unshare --mount --pid --net --uts --ipc --fork --kill-child \
		sh -c 'echo 0 > "$2/cgroup.procs" && exec unshare --cgroup sh "$0" "$@" inside' "$0" "$@" \
		> "$dir/log" 2>&1 < /dev/null 3> "$dir/ready" &
	# A node that dies before it is ready closes the pipe without a line.
	read -r _ < "$dir/ready" || { cat "$dir/log" >&2; exit 1; }
	cat "$cgroup/cgroup.procs" > "$dir/pid"
	exit
fi

exec 4<> "$dir/go"
root=$dir/root
mount --make-rprivate /
mount -t overlay overlay -o "lowerdir=/,upperdir=$dir/upper,workdir=$dir/work" "$root"
# Of /proc/sys only net is the node's own; the rest is the machine's.
mount -t proc proc "$root/proc"
for p in sys sysrq-trigger irq bus fs; do
	[ -e "$root/proc/$p" ] || continue
	mount --bind "$root/proc/$p" "$root/proc/$p"
	mount -o remount,bind,ro "$root/proc/$p"
done
mount --bind "$root/proc/sys/net" "$root/proc/sys/net"
mount -o remount,bind,rw "$root/proc/sys/net"
mount -t sysfs sysfs "$root/sys"
mount -t cgroup2 cgroup2 "$root/sys/fs/cgroup"
mount -o remount,bind,ro "$root/sys"
[ -n "$systemd" ] || mount -o remount,bind,ro "$root/sys/fs/cgroup"
mount -t tmpfs -o mode=755 tmpfs "$root/dev"
mkdir "$root/dev/net" "$root/dev/pts" "$root/dev/shm"
for d in null zero full random urandom tty net/tun; do
	: > "$root/dev/$d"
	mount --bind "/dev/$d" "$root/dev/$d"
done
mount -t devpts -o newinstance,ptmxmode=0666,mode=0620 devpts "$root/dev/pts"
mount -t tmpfs -o mode=1777 tmpfs "$root/dev/shm"
ln -s pts/ptmx "$root/dev/ptmx"
ln -s /proc/self/fd "$root/dev/fd"
for i in 0:stdin 1:stdout 2:stderr; do ln -s "/proc/self/fd/${i%:*}" "$root/dev/${i#*:}"; done
IFS=:
for m in $mounts; do
	mkdir -p "$root$m"
	mount --bind "$m" "$root$m"
done
unset IFS
if [ -n "$systemd" ]; then
	mount -t tmpfs -o mode=755 tmpfs "$root/run"
	mkdir -m 1777 "$root/run/lock"
fi
hostname "$name"
echo "$name" > "$root/etc/hostname"
# What Docker gives a container's network namespace.
echo 0 > /proc/sys/net/ipv4/ip_unprivileged_port_start
echo '0 2147483647' > /proc/sys/net/ipv4/ping_group_range
ip link set lo up
cd "$root"
pivot_root . .
umount -l .
cd /
echo ready >&3
read -r _ <&4
exec 3>&- 4>&-
if [ -n "$systemd" ]; then
	exec env -i container=docker PATH="$PATH" /lib/systemd/systemd systemd.mask=systemd-resolved.service \
		systemd.mask=systemd-networkd.service systemd.mask=nginx.service
fi
# PID 1 reaps what its processes leave behind: a shell does while it waits.
while :; do sleep infinity & wait $!; done
