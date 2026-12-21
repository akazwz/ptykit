# ptykit

Go 写的 PTY 基础库，供上层会话库和 Host 使用。

## 边界

- 只管：开终端、启动程序、读写、改尺寸、等退出、杀进程树。
- 不管：控制码解析、快照、会话、网络、账号、选择 Shell、环境变量白名单。
- 保持纯 Go，不引入 cgo，任何平台都能 `CGO_ENABLED=0` 交叉编译。
- 是通用库：代码、注释、测试、基准、文档和提交说明里不写任何使用方的名字，按能力说（“使用方”“宿主程序”）。私有的机器名、个人路径同样不写（2026-12-20 用户定）。

## 平台

- 系统差异放在 `_darwin.go`、`_linux.go`、`_windows.go`，公共接口只有一份。
- Windows 支持 Win10 22H2 和 Win11。固定自带一个微软官方 ConPTY 正式版，不写系统版兜底，也不为 Win10 写单独分支；若将来必须写，就放弃 Win10。
- ConPTY 文件用 `go:embed` 按架构嵌入 `_windows_<arch>.go`，其他平台的产物里不能有。运行时释放到用户缓存目录，每次加载前校验哈希。
- OpenConsole 的架构必须和机器一致，不是和进程一致，所以 amd64 产物要同时带 arm64 的那份。`conpty.dll` 找不到它时会悄悄改用系统的，因此两个文件校验后要一直锁住。
- 进程树：macOS、Linux 杀掉会话里的所有进程（shell 的每个任务各有进程组，只杀一个组不够）；Linux 另支持 cgroup；Windows 用 Job Object。自己调用 setsid 脱离会话的进程，没有 cgroup 时杀不到。
- macOS、Linux 上，程序退出后先保持僵尸状态，`Close` 时才回收，防止会话号被别的进程复用而误杀。
- macOS 上输出没读完时，程序可能卡在退出：会话首进程退出时，内核要等终端里的输出被读走，只要还有 master 开着就一直等。
- 别的进程开着 `Master` 时，`Process` 关掉自己那份不是最后一次关闭，终端不会因此挂断，所以 `Process.Close` 不靠关闭来结束：macOS、Linux 上每轮杀进程之后清空终端的队列（`TIOCFLUSH`、`TCFLSH`），否则 macOS 上程序卡在退出；Windows 上断开两根管道（`DisconnectNamedPipe`），否则控制台宿主一直等着写。没人读的输出因此在三个平台上都丢弃，那个 `Master` 随后读到 EOF。
- macOS 上打开 `/dev/ptmx` 可能返回内核内部错误码 `EREDRIVEOPEN`，要重试。

## 验证

- 交叉编译通过不等于可用。Windows 的结论必须来自真机或 CI 上的实际运行。
- 性能不许退步，也不许比 Rust 慢（2026-12-10 用户定）：`bench_unix_test.go` 的每一项基准都不比 terminal-rs 的 pty crate 慢，也不比改动之前慢（超出测量噪声即算）。比 Rust 慢或退步的项要查清根因并修掉，不以“Go 的运行时就这样”“只差几个百分点”为由放过；唯一的例外是实测证明的 Go 运行时上限：各种合理的 Go 写法都试过并有数据，依据写进 `docs/performance.md`。确实是测量本身不公平（两边做的事不同）的，改基准让两边做同一件事，并写明理由。
- 性能怎么量见 `docs/performance.md` 的“怎么测”：amd64 和 arm64 各在固定的专用机器上量，开发机只编译和跑功能测试。本机的测量机器和步骤见开发环境说明 `~/dev/control/terminal-bench.md`。
- 升级 ConPTY 的步骤见 `conpty/README.md`。
