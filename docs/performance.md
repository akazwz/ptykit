# 性能：和 Rust 的 pty 比

ptykit 的每一项基准都要不比 terminal-rs 的 pty crate 慢（AGENTS.md）。唯一的例外是实测证明的 Go 运行时上限，依据写在这里。

## 结果

2026-12-10，ptykit 改前 `38eb290`、改后（这一版）、Rust 的 pty（terminal-rs `78bc045` 的 `benches/pty.rs`，到 `878614e` pty 没有变化）。宁波 wuyu-ngb-01（Xeon Platinum 8259CL），Go 1.27.5，rustc 1.100.1，都在这台机器上编。三个程序在核 40–43 上轮流跑，10 轮，取中位数；p 是 Mann-Whitney 秩和检验，小于 0.05 算超出噪声。1 分钟负载 3.1–8.5（别的 agent 在其他核上）。

| 基准 | 改前 | 改后 | Rust | 改后比改前 | 改后比 Rust |
| --- | --- | --- | --- | --- | --- |
| ReadLines | 1371 ns | 1293 ns | 1324 ns | −5.7%（p 0.00） | −2.4%（p 0.03） |
| ReadLinesNoAvail | 1367 ns | 1292 ns | 1318 ns | −5.5%（p 0.00） | −2.0%（p 0.09） |
| ReadLinesWork | 1359 ns | 1294 ns | 1312 ns | −4.8%（p 0.01） | −1.4%（p 0.38） |
| ReadLinesWorkNoAvail | 1462 ns | 1355 ns | 1389 ns | −7.3%（p 0.00） | −2.4%（p 0.05） |
| ReadBulk | 191.7 µs | 193.4 µs | 190.6 µs | +0.9%（p 0.52，噪声） | +1.5%（p 0.85，噪声） |
| Echo | 15.77 µs | 14.51 µs | 13.96 µs | −8.0%（p 0.00） | **+3.9%（p 0.00）**，见下文 |
| EchoGoroutines | 25.52 µs | 23.79 µs | 23.51 µs | −6.8%（p 0.00） | +1.2%（p 0.12，噪声） |
| WriteKey | 1284 ns | 1267 ns | 1290 ns | −1.3%（p 0.16） | −1.7%（p 0.19） |
| ReadAvailableEmpty | 446.9 ns | 409.8 ns | 412.6 ns | −8.3%（p 0.00） | −0.7%（p 0.00） |
| SetReadDeadline | 187.1 ns | 72.9 ns | 88.4 ns | −61.0%（p 0.00） | −17.5%（p 0.00） |
| Resize | 412.1 ns | 344.4 ns | 343.1 ns | −16.4%（p 0.00） | +0.4%（p 0.06），之前几轮 +0.7–1.4%（p < 0.01），见下文 |

ReadLines 一组的改前用的是旧的帮助程序；只换帮助程序、库不变时是 1312 ns（另一轮），库本身的改进约 3%。Echo 每次往返的 CPU：改前 9.4 µs，改后 6.2 µs，Rust 4.9 µs；EchoGoroutines 18.9 µs，Rust 16.5 µs。

## 留下的做法

- **Linux 上读写在 netpoller 里等一个只放 master 的 epoll（`waiter_linux.go`）**：Go 把 netpoller 里的每个描述符都登记成可读加可写（`EPOLLIN|EPOLLOUT|EPOLLRDHUP|EPOLLET`），程序每读走一次输入，master 都会报可写，等回显的读就被叫醒两次。每个方向一个 epoll，里面只放这个方向的 master；放进 netpoller 的是这个 epoll，它只会变得可读，截止时间和 Close 照常对它起作用。Echo 一次往返的上下文切换从 2.37 次降到 1.00 次，CPU 从 9.4 µs 降到 6.2 µs。写的那个 epoll 只在写真要等的时候才登记 master 可写。
- **master 上的系统调用直接进内核（`sys_linux.go`）**：read、write 和 TIOCSWINSZ 用 `syscall.RawSyscall6`，不经过 `unix.Syscall` 去告诉调度器“这个协程可能阻塞”。master 是非阻塞的，这些调用都不等事件，最多短暂等终端的锁；Go 自己的 syscall 包和 x/sys 也把同类调用（kill、epoll_ctl，后者要拿互斥锁）声明成 `//sysnb`。告诉调度器本身有开销：读不到东西的 ReadAvailable 从 448 ns 降到 410 ns；而且所有 P 都闲着时（等回显时就是这样），第一次这样的调用还会把 sysmon 从深睡里叫醒、改回 20 µs 一次的短睡，Echo 每次往返多 0.25 次上下文切换、多约 1 µs CPU。
- **截止时间不急着交给运行时，设置只做一次 CAS（`deadline`）**：SetReadDeadline 只记下时间，有调用要在 netpoller 里等、或正在等时才交给 `os.File`；shim 暂停、恢复读协程那样设了又清、中间没人等的截止时间，不进运行时。时间存成相对终端启动时（带单调时钟读数）的纳秒数，和“已关闭”放在同一个 64 位原子字里，设置就是一次比较交换，不加锁。SetReadDeadline 从 187 ns 降到 73 ns，Rust 是 88.5 ns。这个基准每次还调一次 `time.Now()`：Go 的 `time.Time` 同时读墙钟和单调时钟，41.5 ns，Rust 的 `Instant::now()` 只读单调时钟，19.9 ns；ptykit 自己的部分比 Rust 省得多，抵掉了这 21.6 ns。
- **没有写截止时间时直接写**：只有写不下才进 netpoller 等。WriteKey 比 Rust 快 1.7–3.6%（各轮）。
- **基准里终端中的程序也直接做系统调用（`bench_unix_test.go` 的 `helperRead`、`helperWrite`）**：Rust 基准的帮助程序经 libc 读写，Go 的经 `unix.Read`、`unix.Write` 时多了调度器的记账，ReadLines 每行多 3–5%，记在了读的一方头上。两边做同一件事之后，ReadLines 一组 Go 比 Rust 快 0.5–2%。
- **程序退出后，等着写的 Write 返回 EIO（修 bug）**：Linux 上没有进程再打开终端时，写 master 照样成功，直到缓冲区满，之后每次写都是 EAGAIN，而且每次都叫醒等空间的写者。以前（包括 `38eb290`，那时 master 是 netpoller 里的 `os.File`）这样的 Write 会一直空转、占满一个核，直到 Close；基准里一次 WriteKey 的程序意外退出时，测试进程 7 分钟用掉了 430 s CPU。现在等之前先看 master 是否已挂断（`poll` 的 POLLHUP），挂断就返回 EIO，和 macOS 一样（macOS 上写本来就返回 EIO）。`TestWriteEndsWhenNoneCanRead` 钉住它。基准里那个程序为什么退出没有查清，同样的基准反复跑了 400 次没有再出现。

## 试过、没有留下的

数字都是宁波 wuyu-ngb-01 核 40–43 上交替跑的中位数。

| 做法 | 结果 | 为什么不留 |
| --- | --- | --- |
| master 直接放进 netpoller（`os.NewFile` 或 dup 一份） | Echo 14.98 µs，CPU 8.0 µs，每次往返 2 次切换；嵌套 epoll 14.21 µs、6.2 µs、1 次 | 可写事件把 netpoller 多叫醒一次 |
| 读写阻塞在系统调用里的 epoll_wait（Rust 的做法：master 加 eventfd，改截止时间、Close 时写 eventfd） | 一个协程打字等回显：Echo 13.90 µs，Rust 13.91 µs，CPU 4.99 µs 对 4.87 µs。但 shim 的结构（EchoGoroutines）28.95 µs，对嵌套 epoll 的 23.78 µs 慢 22%；`GOMAXPROCS=1` 时 147 µs 对 22 µs | 协程在系统调用里占着 P，直到 sysmon 收回；等在自己线程上的读者也没法顺手运行它叫醒的协程，每次都要另一个线程接手。Go 没有公开的“进系统调用前先交出 P”的接口（运行时内部的 `entersyscallblock`） |
| 内层 epoll 用边沿触发 | Echo 14.34 µs 对 14.40 µs | 没有差别 |
| Resize 少两层调用（`Terminal.Resize` 能内联，ioctl 直接写进 `resize`） | 347.6 ns 对 347.1 ns | 没有差别 |
| `GOMAXPROCS` 1、2、4 | Echo 不变 | |

Go 1.26、1.27（到 1.27.5）的发布说明里没有和 netpoll、`internal/poll`、`os.File` 的截止时间、`RawConn` 相关的改动。

## 剩下的差距

### Echo：慢约 4%，是 Go 运行时的上限

同一个基准程序里（核 40–43，10 轮）：

- 协程直接阻塞在只放 master 的 epoll 上（把 master 从 ptykit 的 epoll 里拿掉）：13.80 µs，CPU 4.94 µs，比 Rust（14.09 µs，4.88 µs）还快。
- 阻塞在放着 ptykit 的 epoll 的 epoll 上（嵌套，和 netpoller 看到的一样）：多 0.27 µs（14.60 对 14.33 µs）。这一层嵌套是为了躲开 netpoller 的可写事件，不嵌套的代价见上表（多 0.8 µs，多一次切换）。
- ptykit 实际的写法（在 netpoller 里等）：14.64 µs，CPU 6.27 µs。

所以差距是两部分：嵌套 epoll 约 0.27 µs，其余约 0.3–0.6 µs 和 1.3 µs CPU 是协程停放、线程找活（`findRunnable` 先做一次不等待的 netpoll 和偷取，再阻塞在 netpoll 里）、被叫醒后重新调度的路径。不经过这条路径的唯一写法是让协程在系统调用里等，它在 latch 真正用的结构上慢 22%，`GOMAXPROCS=1` 时慢 6 倍（上表）。latch 的 shim 对应 EchoGoroutines，这一项和 Rust 持平。

### Resize：慢 0.7–1.4%（1–5 ns），没有查清

- 不是终端里的程序：换成 Rust 基准的程序，348.2 ns 对 348.1 ns。
- 不是内核：两边内核里的路径逐项相同（`perf diff`，没有一项差到 1%）。
- 不是调用层数：少两层调用没有变化（见上表）。
- 用户态：两次带锁的原子操作（读锁的加和减）在 Go 里占用户态采样的约 32%，Rust 约 31%；系统调用入口 Go 28.4%、Rust 29%。去掉锁和调用层的裸 ioctl 循环是 329.8 ns，加上读锁 341.0 ns，都比 Rust 整个 Resize（343.2 ns）快。剩下的 7 ns 在尺寸检查、构造 `Winsize`、几层调用和返回错误之间，单独拿掉其中任何一项都没测出变化。

## 怎么测

- Rust：terminal-rs 已提交的 HEAD，`git archive` 取出源码，`cargo bench -p pty --no-run` 编出 `benches/pty.rs` 的程序，运行时加 `--bench --benchtime=1s --count=1`。
- Go：`go test -c` 编出测试程序，运行时加 `-test.run='^$' -test.bench=. -test.benchtime=1s -test.count=1`。
- 改前、改后、Rust 三个程序在同一组核上轮流跑，一轮各跑一遍全部基准，至少 10 轮，每项取中位数，用 Mann-Whitney 秩和检验判断差别是否超出噪声（p < 0.05 算差别）。这台机器上 ReadAvailableEmpty 对同一颗 CPU 上的负载敏感，测量期间同一颗 CPU 上不跑别的。
