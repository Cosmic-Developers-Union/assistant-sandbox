// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package proc

import (
	"context"
	stdfs "io/fs"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fd"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/futex"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/inotify"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/locks"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/memory"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/net"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/signal"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/trace"
)

type contextKey struct{}

func WithContext(ctx context.Context, p Proc) context.Context {
	return context.WithValue(ctx, contextKey{}, p)
}

func FromContext(ctx context.Context) (Proc, error) {
	p, ok := ctx.Value(contextKey{}).(Proc)
	if !ok || p.Resources == nil {
		return Proc{}, errno.NotImplemented
	}
	return p, nil
}

type RunSpec struct {
	Parent  PID
	Name    string
	Args    []string
	Dir     string
	Env     map[string]string
	Streams fd.Streams

	IgnoreSignals []signal.Number

	NiceAdjust *int
}

type Control interface {
	Begin(PID, string, []string, string, map[string]string, fd.Streams) (Proc, error)
	Finish(PID, PID, uint8) error

	Run(context.Context, RunSpec) (Proc, error)
}

type Usage struct {
	Self uint64

	Children uint64
}

// ChildState 是 wait4/waitid 观察到的子进程终态。
type ChildState struct {
	PID        PID
	ExitCode   uint8
	ExitSignal uint8
}

// WaitControl 是 wait4/waitid 所需的子进程等待能力:
// parent 由实现从调用进程推断。
// CredentialControl 是每进程身份变更端口(O01);未装配时 setuid/
// setgid 明确 ENOTSUP。
type CredentialControl interface {
	SetCredentials(ctx context.Context, uid, gid uint32) error
}

// GapControl 是运行时启动缺口端口(Q02):文件缺失在 open 失败点上报。
type GapControl interface {
	MissingFile(ctx context.Context, path string)
}

type WaitControl interface {
	// WaitChild 等待调用进程的子进程:target=0 表示任意子进程;
	// nohang 时不阻塞,found=false 表示尚无可回收子进程。
	WaitChild(ctx context.Context, target PID, nohang bool) (ChildState, bool, error)

	// WaitChildGroup 等待指定进程组中的子进程(wait4 负 pid)。
	WaitChildGroup(ctx context.Context, pgid PID, nohang bool) (ChildState, bool, error)

	// HasChildren 报告调用进程是否还有子进程(ECHILD 判定)。
	HasChildren() bool
}

// ForkControl 是 fork/clone(SIGCHLD) 的进程复制端口:实现复制
// 进程表条目、描述符、信号处置与地址空间,执行续接由调用方完成。
type ForkControl interface {
	Fork() (Proc, *memory.Table, error)
}

// ThreadControl 是 clone 线程形态(K01/K02)的端口:内核登记同组
// 线程条目并接线共享资源(地址空间、描述符集合、信号处置);执行
// 续接(同一地址空间、sp/tls/返回值 0)由调用方完成。CLONE_FILES
// 与 CLONE_SIGHAND 随线程形态固定共享。
type ThreadControl interface {
	// CloneThread 在调用线程所属组内创建线程:返回线程条目与共享
	// 地址空间。clearTID 是 CLONE_CHILD_CLEARTID 的登记地址(0=
	// 不登记),线程退出时由内核消费并唤醒 futex 等待者(K03)。
	CloneThread(clearTID uint64) (Proc, *memory.Table, error)

	// FinishThread 结束单个线程:非组长直接清算(无僵尸,join 依赖
	// clear_child_tid 唤醒);组长保留占位直到组完成。signal 非 0
	// 表示致命信号,按 Linux 语义升级为整组结束(K08)。
	FinishThread(id PID, code uint8, sig uint8) error

	// FinishGroup 结束整个线程组(exit_group,H08):全组以同一状态
	// 结束,组长承载退出状态转僵尸并通知父进程。
	FinishGroup(id PID, code uint8, sig uint8) error
}

// ThreadInterruptControl 是线程的信号中断接线(K08):内核把
// signals.Interrupt(tid, n) 递给线程运行器的取消钩子;未接线的
// 线程对中断无响应(遗留 goroutine)。
type ThreadInterruptControl interface {
	BindThreadInterrupt(id PID, hook func(signal.Number))
}

// RobustListControl 是 robust futex 登记端口(K07):set_robust_list
// 登记 {head, len},get_robust_list 查询(允许跨进程查询线程组内
// 成员——本实现按 TID 查询)。
type RobustListControl interface {
	SetRobustList(head, length uint64) error

	RobustList(head *uint64, length *uint64) error
}

// FinishCurrentControl 以当前表内父进程写入终态(K10/H13):fork 子
// 进程的父进程可能已退出并收养给 init——运行 continuation 查询后
// 调用;kernel 侧 procControl 实现。
type FinishCurrentControl interface {
	FinishCurrent(PID, uint8) error
}

// DirectoryControl 是每进程工作目录更新端口(chdir/fchdir,I01)。
type DirectoryControl interface {
	Chdir(ctx context.Context, path string) error
}

// VforkControl 是 vfork(H12)的进程创建端口:子进程是独立进程(新
// PID,描述符表与信号处置按 fork 复制),地址空间与调用方共享;
// 执行续接与父进程暂停(到子进程 exec/exit)由调用方完成。
type VforkControl interface {
	Vfork() (Proc, *memory.Table, error)
}

// SpaceRebindControl 是 vfork 子进程 exec 的地址空间换绑端口(H12):
// Linux 对共享 mm 的进程 exec 换新 mm,父进程保留原空间。执行器先
// Prepare 再装载新映像,成功后 Commit 固化;失败 Discard 回滚,
// 子进程留在原空间继续(旧空间全程未被破坏)。
type SpaceRebindControl interface {
	// PrepareSpace 创建全新空表(沿用原表上限)并暂存为待提交绑定,
	// 返回新表。同一进程重复准备替换先前未提交的准备。
	PrepareSpace() (*memory.Table, error)
	// CommitSpace 把待提交的表接管为进程当前空间(违例上报按本
	// 进程装配)。无准备时报 EINVAL。
	CommitSpace() error
	// DiscardSpace 丢弃待提交的准备;无准备时为空操作。
	DiscardSpace()
}

// LocksControl 是字节范围文件锁表端口(I14):fcntl 文件锁经此
// 访问内核锁表。
type LocksControl interface {
	Locks() *locks.Table
}

// NotifyControl 是文件变更事件扇出端口(I20):inotify 实例跨进程
// 共享内核级扇出注册表,文件类系统调用成功后事件送达全部命中监视。
type NotifyControl interface {
	NotifyBroker() *inotify.Broker
}

// NetControl 是网络命名空间端口(M01/M02):socket 系统调用经 VM
// 独立的命名空间完成撮合,两台 VM 互不可见。
type NetControl interface {
	NetNamespace() *net.Namespace
}

// RobustMemory 是 robust 清算所需的客体内存原语(执行器注入
// 地址空间表)。
type RobustMemory interface {
	Read(ctx context.Context, address uint64, buffer []byte) error

	Write(ctx context.Context, address uint64, buffer []byte) error
}

// RobustExitControl 是线程退出清算端口(K07):exit 时内核遍历
// robust list,把仍持有的 futex 字标记 FUTEX_WAITERS|FUTEX_OWNER_DIED
// 并唤醒等待者。内存原语由调用方注入(内核不持有地址空间)。
type RobustExitControl interface {
	HandleRobustListAtExit(ctx context.Context, mem RobustMemory) error
}

// SignalDeliveryControl 是客户态信号投递端口:执行器在指令边界
// 轮询待投递信号,写信号帧并重定向执行流。
type SignalDeliveryControl interface {
	// PendingDeliverable 返回待投递信号及其登记处置;无则 found=false。
	PendingDeliverable() (signal.Number, signal.ActionConfig, bool)

	// ConsumeSignal 在帧写入后清除挂起位。
	ConsumeSignal(signal.Number)

	// BlockForHandler 并入处置掩码并返回投递前的屏蔽集。
	BlockForHandler(signal.Number, uint64, bool) (uint64, error)

	// RestoreHandlerMask 在 rt_sigreturn 时恢复帧内屏蔽集。
	RestoreHandlerMask(uint64) error

	// AlternateStack 返回登记的备用信号栈;present=false 未登记。
	AlternateStack() (signal.AltStack, bool)

	// SetAlternateStack 登记/清除备用信号栈。
	SetAlternateStack(signal.AltStack) error
}

// ExecControl 是 execve 成功后进程状态的内核侧复位端口(H07):
// 进程表元数据随新映像更新,CLOEXEC 描述符关闭,信号处置、
// 屏蔽集与挂起集合全部复位。
type ExecControl interface {
	// ResetForExec 由执行器在映像替换完成后调用;path/args/env
	// 为新映像的客体路径与参数环境。
	ResetForExec(path string, args []string, env map[string]string) error
}

// SignalKillControl 是 kill/tgkill/进程组发送的投递端口。
type SignalKillControl interface {
	// KillSignal 按 kill(2) 的 pid 语义发送:pid>0 目标进程,
	// pid=0 调用方进程组,pid=-1 除调用方外的全部进程,pid<-1 进程组 -pid。
	KillSignal(pid int64, number signal.Number) error

	// Tgkill 按 tgkill(2) 投递线程定向信号(K08):tid 必须属于
	// tgid 的线程组,否则 ESRCH。
	Tgkill(tgid, tid int64, number signal.Number) error
}

// FutexControl 是 futex 系统调用(K05)的同步端口:暴露内核的
// futex 等待表;表按 {所有者,客体地址} 键控。
type FutexControl interface {
	FutexTable() *futex.Table
}

// TidAddressControl 是 set_tid_address(K03)的登记端口与退出清算
// 回调:SetTidAddress 登记 clear_child_tid 地址,TidAddress 查询,
// ClearTidAtExit 由执行器在运行流终止时调用(写零回调由执行器
// 注入,内核不持有客体地址空间)。
type TidAddressControl interface {
	SetTidAddress(address uint64) error

	TidAddress() uint64

	ClearTidAtExit(ctx context.Context, write func(context.Context, uint64, []byte) error)
}

// SessionControl 是 setsid/setpgid/getpgid/getsid 的会话与进程组端口
// (H11):pid=0 表示调用方自身,负值非法;实现按 Linux 权限规则校验
// (目标必须是调用方或其子进程、同会话、非会话组长)。
type SessionControl interface {
	// SetPGID 把目标进程移入进程组;pgid=0 表示以目标进程号为组号。
	SetPGID(pid int64, pgid int64) error

	// SetSID 为调用方建立新会话(调用方成为组长)。
	SetSID() error

	// GetPGID 返回目标进程的进程组号。
	GetPGID(pid int64) (uint64, error)

	// GetSID 返回目标进程的会话号。
	GetSID(pid int64) (uint64, error)
}

// TraceRecorder 是受限系统调用追踪的记录端口(G08):只记录
// PID/TID、调用编号、结果与耗时,不得携带路径、参数或缓冲区内容。
type TraceRecorder interface {
	// RecordSyscall 记录一次系统调用;result 为返回值,失败时为 -errno。
	RecordSyscall(pid, tid uint64, number uint64, result int64, duration trace.Duration)
}

// SignalDispositionControl 是 rt_sigaction/rt_sigprocmask 的登记端口。
type SignalDispositionControl interface {
	SetSignalAction(signal.Number, signal.ActionConfig) error
	SignalAction(signal.Number) (signal.ActionConfig, error)
	SwapSignalAction(signal.Number, signal.ActionConfig) (signal.ActionConfig, error)
	SetSignalMask(signal.MaskHow, uint64) (uint64, error)
	SignalMask() (uint64, error)
}

type UsageControl interface {
	Usage(PID) (Usage, error)
}

type TableControl interface {
	Processes() []Proc
}

type SignalControl interface {
	Signal(PID, signal.Number) error

	Exists(PID) (bool, error)
}

type UmaskControl interface {
	SetUmask(PID, stdfs.FileMode) error
}

type PriorityControl interface {
	Nice(PID) (int, error)

	SetNice(PID, int) error
}

type JobSpec struct {
	Queue    byte
	Deadline uint64
	Nice     int
	Dir      string
	Env      map[string]string
	Mail     bool
	Script   string
}

type PrintSpec struct {
	Destination string
	Copies      int
	Title       string

	Copy   bool
	Notify bool
	Write  bool
	Body   string
}

type Scheduler interface {
	QueueJob(context.Context, JobSpec) (string, error)

	ListJobs(context.Context) ([]string, error)

	RemoveJob(context.Context, string) (bool, error)

	ReadJob(context.Context, string) (string, error)

	QueuePrint(context.Context, PrintSpec) (string, error)

	ListPrintRequests(context.Context) ([]string, error)

	RunDueJobs(context.Context) error
}

const ArgMax = 128 << 10

type SystemConfiguration struct {
	BootTime int64

	BootDeclared bool

	ChildMax int64

	ArgMax int64
}

type SystemControl interface {
	SystemConfiguration() (SystemConfiguration, error)
}

// ExecutionScheduling 是进程执行权排队端口(H02/H03):单核语义下,
// 时间片用尽或进入(可能阻塞的)系统调用时让出执行权排到队尾,
// 驻停(SIGSTOP)与退出归还执行权;阻塞在等待队列的进程不持有
// 执行权,不占用其他进程的执行时间片。未装配时进程独立执行。
type ExecutionScheduling interface {
	// Enter 排队获取执行权;上下文结束或内核关闭时返回错误。
	Enter(ctx context.Context) error

	// Slice 让出执行权并等待下一轮;没有其他等待者时立即继续。
	Slice(ctx context.Context) error

	// Leave 归还执行权(进入长期阻塞、驻停或退出前);幂等。
	Leave() error
}
