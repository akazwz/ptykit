# 性能：和 Rust 的 pty 比

ptykit 的每一项基准都要不比 terminal-rs 的 pty crate 慢（AGENTS.md）。唯一的例外是实测证明的 Go 运行时上限，依据写在这里。

## 结果

2026-12-10。改前是 ptykit `539bd4e`，改后是这一版，Rust 是 terminal-rs `c382c6d` 的 `benches/pty.rs`。Go 1.27.5，rustc 1.100.1。几个程序轮流跑，至少 10 轮，每项取中位数；p 是 Mann-Whitney 秩和检验，小于 0.05 算超出噪声。

### Linux（amd64）

宁波 wuyu-ngb-01（Xeon Platinum 8259CL，Cascade Lake），核 40–43，10 轮。

| 基准 | 改前 | 改后 | Rust | 改后比改前 | 改后比 Rust |
| --- | --- | --- | --- | --- | --- |
| ReadLines | 1328 ns | 1315 ns | 1357 ns | −1.0%（p 0.85） | −3.1%（p 0.02） |
| ReadLinesNoAvail | 1324 ns | 1353 ns | 1335 ns | +2.2%（p 0.35，噪声） | +1.3%（p 0.52，噪声） |
| ReadLinesWork | 1325 ns | 1308 ns | 1353 ns | −1.2%（p 0.57） | −3.4%（p 0.19） |
| ReadLinesWorkNoAvail | 1355 ns | 1370 ns | 1399 ns | +1.1%（p 0.52，噪声） | −2.0%（p 0.31） |
| ReadBulk | 193.2 µs | 191.8 µs | 199.6 µs | −0.7%（p 0.73） | −3.9%（p 0.06） |
| Echo | 14.57 µs | 14.48 µs | 13.94 µs | −0.6%（p 0.91） | **+3.9%（p 0.00）**，运行时上限，见下文 |
| EchoGoroutines | 23.87 µs | 21.11 µs | 23.79 µs | −11.6%（p 0.00） | −11.3%（p 0.00） |
| WriteKey | 1298 ns | 1250 ns | 1314 ns | −3.7%（p 0.12） | −4.9%（p 0.01） |
| ReadAvailableEmpty | 411.0 ns | 409.1 ns | 413.0 ns | −0.5%（p 0.19） | −1.0%（p 0.02） |
| SetReadDeadline | 72.9 ns | 73.0 ns | 89.0 ns | +0.1%（p 0.45） | −18.0%（p 0.00） |
| Resize | 347.6 ns | 343.2 ns | 345.4 ns | −1.3%（p 0.00） | −0.6%（p 0.06） |

ReadLinesNoAvail、ReadLinesWorkNoAvail 的改后比改前在前一轮 10 轮（改前、只改了 Linux 系统调用的一版、Rust）里是 −0.5%、+1.3%（p 0.68、0.07），这一轮是 +2.2%、+1.1%，两次都在噪声内；这两项在 Linux 上没有改动过的代码。EchoGoroutines 的改后用的是新的 `WriteAvailable`（下文），改前的基准每个按键都经 channel 交给写协程。每次往返的 CPU：Echo 改后 6.29 µs、Rust 4.85 µs；EchoGoroutines 13.63 µs、Rust 16.63 µs。

### macOS（arm64）

第二台 Mac `m1pro`（Apple M1 Pro），10 轮。

| 基准 | 改前 | 改后 | Rust | 改后比改前 | 改后比 Rust |
| --- | --- | --- | --- | --- | --- |
| ReadLines | 1278 ns | 1253 ns | 1252 ns | −2.0%（p 0.00） | +0.1%（p 0.62，噪声） |
| ReadLinesNoAvail | 1342 ns | 1309 ns | 1299 ns | −2.4%（p 0.00） | +0.8%（p 0.06，噪声） |
| ReadLinesWork | 1190 ns | 1165 ns | 1136 ns | −2.1%（p 0.00） | **+2.5%（p 0.00）**，见下文 |
| ReadLinesWorkNoAvail | 1154 ns | 1129 ns | 1101 ns | −2.1%（p 0.00） | **+2.5%（p 0.00）**，见下文 |
| ReadBulk | 297.8 µs | 278.3 µs | 279.8 µs | −6.6%（p 0.00） | −0.6%（p 0.52） |
| Echo | 8.15 µs | 7.69 µs | 7.08 µs | −5.6%（p 0.00） | **+8.6%（p 0.00）**，运行时上限 |
| EchoGoroutines | 17.39 µs | 15.54 µs | 11.60 µs | −10.6%（p 0.00） | **+34.0%（p 0.00）**，运行时上限 |
| WriteKey | 1634 ns | 1724 ns | 1602 ns | **+5.5%（p 0.00）** | **+7.6%（p 0.00）**，运行时的双稳态，见下文 |
| ReadAvailableEmpty | 399.0 ns | 381.2 ns | 375.0 ns | −4.5%（p 0.00） | +1.6%（p 0.01），libc 调用的上限 |
| SetReadDeadline | 96.7 ns | 51.4 ns | 39.8 ns | −46.8%（p 0.00） | **+29.2%（p 0.00）**，全在调用方的 `time.Now()` |
| Resize | 3668 ns | 3607 ns | 3589 ns | −1.7%（p 0.00） | +0.5%（p 0.08，噪声） |

每次操作的系统调用和上下文切换（改后 / Rust）：Echo 4.08 / 4.00 次、1.06 / 1.00 次；EchoGoroutines 15.75 / 8.00 次、3.09 / 3.00 次；WriteKey 1.36 / 1.00 次、0.33 / 0.00 次。

## 留下的做法

- **Linux 上读写在 netpoller 里等一个只放 master 的 epoll（`waiter_linux.go`）**：Go 把 netpoller 里的每个描述符都登记成可读加可写（`EPOLLIN|EPOLLOUT|EPOLLRDHUP|EPOLLET`），程序每读走一次输入，master 都会报可写，等回显的读就被叫醒两次。每个方向一个 epoll，里面只放这个方向的 master；放进 netpoller 的是这个 epoll，它只会变得可读，截止时间和 Close 照常对它起作用。Echo 一次往返的上下文切换从 2.37 次降到 1.00 次，CPU 从 9.4 µs 降到 6.2 µs。写的那个 epoll 只在写真要等的时候才登记 master 可写。
- **macOS 和 Linux 共用一份等待和截止时间的实现（`waiter_unix.go`）**，各系统只给出“在哪里等”（`waitFiles`）和“系统调用怎么发”（`sys_*.go`）。macOS 上在 netpoller 里的是 master 的一个 dup：kqueue 不能像 Linux 的 epoll 那样嵌套着放进 netpoller（下表）。macOS 以前读写走 `os.File`，截止时间每次都进运行时；改用共用实现后 SetReadDeadline 从 96.7 ns 降到 51.4 ns，ReadBulk 从 297.8 µs 降到 278.3 µs，Echo 从 8.15 µs 降到 7.69 µs。
- **master 上的系统调用不告诉调度器（`sys_linux.go`、`sys_darwin.go`）**：master 是非阻塞的，read、write 和 TIOCSWINSZ 都不等事件，最多短暂等终端的锁；Go 自己的 syscall 包和 x/sys 也把同类调用（kill、epoll_ctl，后者要拿互斥锁）声明成 `//sysnb`。告诉调度器本身有开销：Linux 上读不到东西的 ReadAvailable 从 448 ns 降到 410 ns；而且所有 P 都闲着时（等回显时就是这样），第一次这样的调用还会把 sysmon 从深睡里叫醒、改回 20 µs 一次的短睡，Echo 每次往返多 0.25 次上下文切换、多约 1 µs CPU。
  - Linux amd64 上用本包的汇编 `syscall3`（`sys_linux_amd64.s`）直接 `SYSCALL`，从调用处直接调到，少一层 Go 函数；其他架构用 `syscall.RawSyscall6`。连同下一条，Resize 从 347.6 ns 降到 343.2 ns（−1.3%，p 0.00），和 Rust 持平。
  - macOS 上系统调用要经 libc：本包自己的跳板（`sys_darwin_*.s`，和 x/sys/unix 一样用 `go:cgo_import_dynamic` 引入 `read`、`write`、`ioctl`）加 `syscall.rawSyscall`（x/sys/unix 的 `RawSyscall` 也是它），`CGO_ENABLED=0` 照样能编。
- **`Terminal.Resize` 能内联，ioctl 直接写进 `resize`**：Go 这边从基准到内核原来是 5 层调用，Rust 是 3 层（`Terminal::resize` 尾跳到 `imp::resize`，再到 glibc 的 `ioctl`）。尺寸检查挪进各系统的实现，`Resize` 只剩一次转调，编译器把它内联；`setWinsize` 也能内联。单核 40 上 12 轮：347.6 → 344.5 ns（−1.0%，p 0.001），Rust 342.9 ns；再加上汇编的 `syscall3`，341.7 ns（再 −0.5%，p 0.03），Rust 342.6 ns。上一轮试过同样的改法，在 4 个核上交替量时 347.6 对 347.1 ns，淹没在噪声里；单核上的差别稳定。
- **截止时间不急着交给运行时，设置只做一次 CAS（`deadline`）**：SetReadDeadline 只记下时间，有调用要在 netpoller 里等、或正在等时才交给 `os.File`；shim 暂停、恢复读协程那样设了又清、中间没人等的截止时间，不进运行时。时间存成相对终端启动时（带单调时钟读数）的纳秒数，和“已关闭”放在同一个 64 位原子字里，设置就是一次比较交换，不加锁。Linux 上 SetReadDeadline 从 187 ns 降到 73 ns，Rust 是 89 ns。这个基准每次还调一次 `time.Now()`：Go 的 `time.Time` 同时读墙钟和单调时钟，Linux 上 41.5 ns，Rust 的 `Instant::now()` 只读单调时钟，19.9 ns；ptykit 自己的部分比 Rust 省得多，抵掉了这 21.6 ns。
- **`Terminal.WriteAvailable`：写下终端此刻收得下的，从不等待**，和 Rust 的 `write_available` 一样：有 Write 正在进行时什么都不写（否则会插到那次 Write 剩下的部分前面），不管写截止时间。从连接上取输入的协程用它直接写，只把没写进去的交给在 Write 里等的写协程，一个按键进终端不用叫醒另一个协程。Windows 上先问输入管道还有多少空位（`NtQueryInformationFile` 的 `WriteQuotaAvailable`），只发这么多的一个 overlapped `WriteFile`（事件句柄最低位置 1，完成通知不进运行时的完成端口），管道当场收下，等它完成。以前照 Rust 的做法整段发出、没立刻完成就取消：被取消的写报告一个字节也没写，哪怕控制台宿主已经读走了，调用方把剩下的再交一次，程序就收到两份（4 MiB 的粘贴反复交给它，hp 上 3/3 次程序收到的内容不对，`TestWriteAvailableWritesWhatItSays`）。EchoGoroutines（shim 的结构）以前每个按键都经 channel 交给写协程，Rust 的基准早就是这样写的；两边做同一件事之后，Linux 上 23.87 → 21.11 µs，每次往返的上下文切换从 2.4 次降到 1.5 次，比 Rust（23.79 µs、4.0 次）快 11%；macOS 上 17.39 → 15.54 µs。latch 的 shim 改用它之后才有这个收益（`queueInput`）。
- **没有写截止时间时直接写**：只有写不下才进 netpoller 等。
- **只在读可能要等时才让 netpoller 看着 master 的输入（`waiter_unix.go` 的 `watchRead`、`unwatchRead`）**：netpoller 看着 master 时，程序每写一次都叫醒一个等在 netpoller 里的线程，不管有没有人在读；读的一方忙着处理上一块时（latch 的 shim 把读到的发给服务端），seq 下就是每行叫醒一次。所以读到截止时间、读者暂停（没有 Read 在进行时设一个已经过去的截止时间，shim 就是这样暂停读的）时不再看着它；macOS 上一次不用等就读到输入的 Read 也不再看着它（`unwatchWhenFound`）。不看着时 Read 先直接读，读到 EAGAIN 才重新看着、在 netpoller 里等，所以一直跟不上程序的读者从不进 netpoller，每个输入都要等的读者（等回显）一直看着。macOS 上“看着”就是 netpoller 里有一个 master 的 dup，不看着时关掉它；Write 要等空间时也用这一个，没有就建一个，等完、读也不看着了才关；一方放下它而另一方还在用时，清掉这一方的截止时间（`deadline.detach`，`TestAReadDeadlineIsNotLeftForTheNext`）。Linux 上是内层 epoll 里的 master 在 `EPOLLIN` 和 0 之间改（`EPOLL_CTL_MOD`）。
  - 2026-12-14，改前是 `ddda6cb`，交替 10 轮。macOS（m1pro）：ReadLines −3.0%、ReadLinesNoAvail −3.8%、ReadLinesWork −1.4%、ReadLinesWorkNoAvail −1.5%、ReadBulk −2.3%（p 都是 0.00）；Echo、EchoGoroutines、SetReadDeadline、Resize 在噪声内；WriteKey +0.5%（p 0.04，这一项本来是双稳态的，见下文；同样的写路径在前一次 10 轮里是 −0.3%，p 0.31）；ReadAvailableEmpty +1.0%（p 0.01），它的代码没有改动，两份二进制里它一样大，基准循环和 libc 的 read 跳板的对齐不同。Linux（wuyu-ngb-01，核 40–43）：除 SetReadDeadline 外都在噪声内；SetReadDeadline 72.9 → 73.3 ns（+0.5%，p 0.00），快路径和改前的指令一样（`deadline.set` 先看一个原子字，没有 Read 在等、也没有看着时直接返回），同一轮里没有改动的 ReadAvailableEmpty 也 +0.8%（p 0.05），按二进制布局的差别看。
  - latch 的 shim 上（m1pro，`bench_server`，交替 3 轮）：`cat` 87.6 → 124.8 MB/s，每 MB 的 CPU 21.9 → 14.2 ms，耗能 42.6 → 31.6 mJ；seq、安静时的按键回显不变。另一个终端全速输出时，按键回显的 p90、p99 从约 124、172 µs 到约 173、255 µs：那个终端从约 109 MB/s 变成约 165 MB/s。只关掉 macOS 上“读到就有就摘掉”时它回到 104 MB/s，回显也回到 123、171 µs（交替 6 轮，p 0.6、0.5），所以变的是负载，不是每个按键的路径。
  - EchoGoroutines 在另一次 10 轮里是 +1.2%（p 0.01），其余几次是 0.0%（p 0.60）、−0.6%（15 轮，p 0.01）、−0.5%（p 0.57）；改后的中位数每次都是 15.5–15.7 µs，变的是改前（15.43–15.61 µs），按这个基准自己的波动看。
- **基准里终端中的程序也直接做系统调用（`bench_unix_test.go` 的 `helperRead`、`helperWrite`，就是本包的 `sysRead`、`sysWrite`）**：Rust 基准的帮助程序直接调 libc 读写，Go 的经 `unix.Read`、`unix.Write` 时多了调度器的记账，Linux 上 ReadLines 每行多 3–5%，记在了读的一方头上。macOS 上以前还没有改过来。
- **程序退出后，等着写的 Write 返回 EIO（修 bug）**：Linux 上没有进程再打开终端时，写 master 照样成功，直到缓冲区满，之后每次写都是 EAGAIN，而且每次都叫醒等空间的写者。以前这样的 Write 会一直空转、占满一个核，直到 Close。现在等之前先看 master 是否已挂断（`poll` 的 POLLHUP），挂断就返回 EIO，和 macOS 一样（macOS 上写本来就返回 EIO）。`TestWriteEndsWhenNoneCanRead` 钉住它。

## 试过、没有留下的

Linux 的数字是宁波 wuyu-ngb-01 核 40–43 上交替跑的中位数，macOS 的是 m1pro。

| 做法 | 结果 | 为什么不留 |
| --- | --- | --- |
| master 直接放进 netpoller（`os.NewFile` 或 dup 一份），Linux | Echo 14.98 µs，CPU 8.0 µs，每次往返 2 次切换；嵌套 epoll 14.21 µs、6.2 µs、1 次 | 可写事件把 netpoller 多叫醒一次 |
| 读写阻塞在系统调用里的 epoll_wait（Rust 的做法：master 加 eventfd，改截止时间、Close 时写 eventfd） | 一个协程打字等回显：Echo 13.90 µs，Rust 13.91 µs，CPU 4.99 µs 对 4.87 µs。但 shim 的结构（EchoGoroutines）28.95 µs，对嵌套 epoll 的 23.78 µs 慢 22%；`GOMAXPROCS=1` 时 147 µs 对 22 µs | 协程在系统调用里占着 P，直到 sysmon 收回；等在自己线程上的读者也没法顺手运行它叫醒的协程，每次都要另一个线程接手 |
| 同上，但进系统调用前先交出 P（`go:linkname` 到运行时的 `entersyscallblock`，原型） | Echo 14.49 µs，CPU 9.82 µs，每次往返 2.3 次切换（在 netpoller 里等：14.37 µs、6.21 µs、1.0 次）；EchoGoroutines 28.83 µs 对 23.52 µs | 交出 P 时，因为没有协程在 netpoller 里等、这又是最后一个在跑的 P，运行时（`handoffp`）每次都叫醒一个线程去轮询网络，多 1 次切换；回来时 `exitsyscall` 又叫醒 sysmon，多 0.26 次（`GODEBUG=schedtrace` 下降到 2.00 次） |
| PGO（用 Echo 的 CPU profile 编） | Echo 14.72 µs 对 14.66 µs（p 0.64），EchoGoroutines 在噪声内 | 没有差别 |
| `GOEXPERIMENT=newinliner` | Echo 14.56 µs 对 14.66 µs（p 0.88） | 没有差别；Go 1.27.5 的实验里没有动调度器或 netpoller 的 |
| 运行时去掉 `findRunnable` 里不等待的那次 netpoll（`go build -overlay` 改运行时，只为测量） | Echo CPU 少 0.25 µs，时间不变（14.29 对 14.24 µs）；EchoGoroutines 慢 9% | 不能发布，而且没有收益 |
| master 直接放进 netpoller，再从运行时的 epoll 里去掉它的 `EPOLLOUT`（读 `/proc/self/fdinfo` 找到运行时的 epoll、`EPOLL_CTL_MOD`，只为测量） | Echo 13.99 µs，Rust 13.69 µs（+2.2%，p 0.01），嵌套 epoll 14.24 µs | 动了运行时的内部状态，不能发布；它量出了嵌套 epoll 的代价（约 0.25 µs），见下文 |
| 内层 epoll 用边沿触发 | Echo 14.34 µs 对 14.40 µs | 没有差别 |
| 基准的帮助程序换成 Rust 基准的那个（只为排查 Resize） | Go 不变；Rust 内核里少 9 条指令 | 不是 Resize 差距的来源 |
| `GOMAXPROCS` 1、2、4 | Echo 不变 | |
| macOS：只放 master 的 kqueue 放进 netpoller（Linux 的做法） | kqueue 描述符加 `EVFILT_WRITE` 返回 EINVAL，`os.File` 报 “file type does not support deadline” | 做不到：运行时对每个描述符都同时登记可读和可写 |
| macOS：只登记 master 的可读（`EVFILT_READ`） | | 做不到：`runtime.netpollopen` 固定登记两者（`EV_CLEAR`，伴随描述符一生），没有公开接口 |
| macOS：只在有读要等时才把 master 的 dup 放进 netpoller，等完就关 | Echo 7.74 → 8.69 µs（+12%），EchoGoroutines +13% | 每次停放多 dup、`kevent` 登记、close 三次系统调用；Echo 每次往返都要停放，每次操作的系统调用从 4.1 次变成约 7 次。留下的做法只在读者跟上程序、要等时才重新看着 |
| macOS：读、写各用自己的 dup（写的只在 Write 等空间时有） | latch 的 shim 上，把 4 MB 粘进一个读完输入的程序：13.6 → 11.8 MB/s，每 MB 的 CPU 72.9 → 84.0 ms，全在内核（交替 6 轮） | netpoller 给每个 dup 都登记可读和可写，两个 dup 时程序每读走一次输入都报两次可写；共用一个后 13.7 MB/s、72.7 ms |
| Linux：一次不用等就读到输入的 Read 也不再看着 master（macOS 的做法） | ReadLinesWork +2.4%（p 0.01），CPU +2.3% | 读者每次落后再跟上都多两次 `epoll_ctl`，比省下的唤醒贵 |
| macOS：连续两次不用等就读到输入才不再看着（只有一次时常常是马上又要等的读者） | ptykit 的基准不变；latch 的 shim 上 `cat` 116 → 88 MB/s、每 MB 的 CPU 15.6 → 21.9 ms（交替 3 轮） | shim 读到一块就去发，下一次读通常就不用等，只等一次就取消正是它要的 |
| macOS：写改回经 `unix.Write`（告诉调度器）或 `os.File.Write`，读改回经 `unix.Read`，不用 dup | WriteKey 仍以慢状态为主（见下文） | 和这些写法无关 |

Go 1.26、1.27（到 1.27.5）的发布说明和 `GOEXPERIMENT`、`GODEBUG` 里没有和 netpoll、`internal/poll`、`os.File` 的截止时间、`RawConn` 相关的改动或开关。

JCC 对齐（Cascade Lake 的跳转指令跨 32 字节边界时要绕开解码缓存）两边都处理了：Go 的汇编器在 amd64 上默认把跳转挪开 32 字节边界，terminal-rs 从 `878614e` 起给 LLVM 加了 `-x86-branches-within-32B-boundaries`。

## 剩下的差距

### Echo：Linux 上慢约 4%，是 Go 运行时的上限

同一个基准程序里（核 40–43，10 轮）：

- 协程直接阻塞在只放 master 的 epoll 上（把 master 从 ptykit 的 epoll 里拿掉）：13.80 µs，CPU 4.94 µs，比 Rust（14.09 µs，4.88 µs）还快。
- 阻塞在放着 ptykit 的 epoll 的 epoll 上（嵌套，和 netpoller 看到的一样）：多 0.27 µs（14.60 对 14.33 µs）。master 直接放进 netpoller、只为测量从运行时的 epoll 里去掉它的可写事件时，Echo 是 13.99 µs，嵌套的 14.24 µs，也是 0.25 µs。这一层嵌套是为了躲开 netpoller 的可写事件，不嵌套的代价见上表（多 0.8 µs，多一次切换）。
- 不嵌套、也没有多余的可写事件时，仍比 Rust 慢 2.2%（13.99 对 13.69 µs，p 0.01）：这约 0.3 µs 是协程停放、线程找活（`findRunnable` 先做一次不等待的 netpoll 和偷取，再阻塞在 netpoll 里）、被叫醒后重新调度的路径。去掉那次不等待的 netpoll 只省 CPU、不省时间（上表）。

所以差距是两部分：嵌套 epoll 约 0.25 µs，运行时的停放和唤醒约 0.3 µs。前一部分要么嵌套、要么承受可写事件（更慢），Go 没有公开接口只登记一个方向；后一部分不经过运行时的写法只有让协程在系统调用里等，交不交出 P 都更慢（上表）。PGO、`newinliner` 都没有变化。latch 的 shim 对应 EchoGoroutines，这一项比 Rust 快 11%。（推断：各种写法和运行时实验都量过，剩下的是运行时停放和唤醒的路径；没有改运行时去掉这条路径再量过。）

### macOS：Echo 慢 8.6%、EchoGoroutines 慢 34%，是 Go 运行时在 kqueue 上的上限

同样两种形状换成 Unix 套接字、对端是同一个 Rust 写的回显进程、完全不经过 ptykit（对照程序各跑两次，每次 5 段取中位数）：

| 形状 | macOS Go | macOS Rust | Linux Go | Linux Rust |
| --- | --- | --- | --- | --- |
| 一个协程写了等回显（Echo 的形状） | 5.01 µs | 4.19 µs（Go +19.5%） | 8.70 µs | 6.49 µs（Go +34%） |
| 两条中转（EchoGoroutines 的形状） | 11.22 µs | 7.94 µs（Go +41%） | 15.26 µs | 16.88 µs（Go −9.6%） |

Go 这边用的是标准的 `net.Conn`（netpoller），Rust 是线程阻塞读。macOS 上 Go 的协程经 kqueue 停放、唤醒，本身就比 Rust 的线程慢这么多，Linux 上则不然。Linux 上标准 `net.Conn` 的 Echo 形状慢 34%，原因就是可写事件多唤醒一次，ptykit 用嵌套 epoll 躲开后只差 3.9%。macOS 上 ptykit 的 Echo（+8.6%）、EchoGoroutines（+34%）都比纯 Go 的基线离 Rust 更近；EchoGoroutines 的三处等待里有两处是套接字，ptykit 管不到。macOS 上能做的嵌套、只登记一个方向都做不到（上表）。（推断：没有改运行时去量 kqueue 停放路径本身。）

### macOS：每次调 libc 多约 13 ns；SetReadDeadline 的差距在调用方的 `time.Now()`

- macOS 上系统调用必须经 libc，Go 每次都要切到系统栈（`asmcgocall`）、走运行时的通用跳板。一次立刻失败的 `read(-1)`：Go（本包的 `sysRead`）166 ns，Rust 153 ns，多约 13 ns（3 次，各次差别不到 1 ns）。ReadAvailableEmpty（一次 read）只差 6.2 ns，在这个范围内。（已证实。）
- SetReadDeadline 的基准每次调一次 `time.Now()`，和 Rust 基准每次调 `Instant::now()` 对应；ptykit 自己不读时钟（`deadline.stateOf` 只把传入时间的单调读数相减）。macOS 上 `time.Now()` 要经 libc 读墙钟和单调时钟各一次，33.9 ns，`Instant::now()` 17.4 ns，差 16.5 ns，比整项的差距（11.6 ns）还大：去掉取时钟，ptykit 是 17.5 ns，Rust 是 22.4 ns。接口收的是 `time.Time`，Go 里得到“现在”的 `time.Time` 只有 `time.Now()`。（已证实。）
- ReadLinesWork、ReadLinesWorkNoAvail 慢 2.5%（28 ns）：每次操作约一次 read，按上一条能解释约 13 ns，其余没有查。（部分推断，未验证。）

### macOS：WriteKey 慢 5.5–7.6%，是运行时登记的可写事件造成的双稳态

- 机制（已证实）：Go 运行时把 netpoller 里的每个描述符都登记成可读加可写（`netpollopen`，`EV_CLEAR`，伴随描述符一生），读要在 netpoller 里等，所以 master 一直在 kqueue 里；XNU 里程序每读一次输入（`ptsread`）都无条件激活 master 的可写事件（`ptcwakeup(tp, FWRITE)`；master 的可写过滤器只要输入缓冲没满就为真）。Go 进程里总有一个线程带超时阻塞在 kevent 里（运行时自己的定时器），Rust 进程里没有。
- 结果：进程会落进两种状态之一。快状态每次写约 1.63 µs、0.01 次切换；慢状态每 3 次写左右那个线程被叫醒一次、拿一个 P 找活、再睡回去，每次写约 1.72 µs、0.33 次切换、多 0.36 次系统调用。写本身从不遇到 EAGAIN（计数为 0）。
- 落进哪个状态取决于节奏，而不是某段代码：改前的库在几批里分别是 0/10、1/8、3/8 次落进慢状态（采样时恰好就采到一次慢状态），改前的库配 Rust 写的 sink 也有 1/4；改后在每一批都是全慢（10/10、8/8、8/8、4/4）。逐项替换都没有让它回到快状态：写改回 `unix.Write` 或 `os.File.Write`、读改回 `unix.Read`、不用 dup、帮助程序换成 `unix.Read` 或 Rust 写的，都还是以慢状态为主；只有读写全改回 `os.File` 的那版，一批里 1/8，另一批 4/4。
- 能根治的办法是让 master 不在 kqueue 里登记可写，macOS 上做不到（上表）。（机制已证实；改后为什么几乎总落进慢状态，只推断是节奏，没有查清。）

## 怎么测

- Rust：terminal-rs 已提交的 HEAD，`git archive` 取出源码，`cargo bench -p pty --no-run` 编出 `benches/pty.rs` 的程序，运行时加 `--bench --benchtime=1s --count=1`。
- Go：`go test -c` 编出测试程序，运行时加 `-test.run='^$' -test.bench=. -test.benchtime=1s -test.count=1`。
- 改前、改后、Rust 几个程序在同一组核上轮流跑，每轮换一次顺序，一轮各跑一遍全部基准，至少 10 轮，每项取中位数，用 Mann-Whitney 秩和检验判断差别是否超出噪声（p < 0.05 算差别）。一台机器上同时只跑一组测量。
- amd64 在宁波 wuyu-ngb-01 上，只用核 40–47（`taskset`），在那里编。这台机器上 ReadAvailableEmpty 对同一颗 CPU 上的负载敏感，测量期间同一颗 CPU 上不跑别的。
- arm64 在第二台 Mac `m1pro`（Apple M1 Pro）上量，主 Mac 只编译：在主 Mac 上编出 arm64 的 Go 测试程序和 Rust 基准程序（`cargo bench --no-run`，程序在 `target/release/deps`），`rsync -rlp --checksum` 到 `m1pro:~/.cache/terminal-bench/<项目>-<任务>/`，那里什么都不装。每次测量都要拿锁：`ssh m1pro '/usr/bin/lockf ~/.cache/terminal-bench/.lock <命令>'`，几个 agent 共用这台机器，锁只用于计时测量；功能测试、race、vet 在主 Mac 上跑。用完删掉自己的目录。不经 tty 的 ssh 也能跑（库自己开 PTY），但不要用 `nohup … &` 在后台启动测试：那样启动的进程忽略 SIGINT、SIGHUP，终端里的程序继承下来，信号相关的测试会失败。
- 主 Mac 上的数字和 m1pro 的不能比；2026-12-10 以前 macOS 的结果都是在主 Mac 上量的。
- 一项改动先看每次操作的计数，再花 10 轮计时：Linux 上 `perf stat` 的指令、周期、上下文切换（宁波上 `perf_event_paranoid` 是 −1），macOS 上基准自己报的 `sys/op`、`csw/op`（`proc_pid_rusage`）。这些数不受机器上别的负载影响，一次就准；明显多了指令、系统调用或切换的改动不用再计时。
