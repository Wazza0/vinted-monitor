//! Finds a running hub, or starts one and stops it again on exit.

use std::{
    env,
    fs::{self, File},
    io,
    net::{IpAddr, Ipv4Addr, SocketAddr, TcpStream, ToSocketAddrs},
    os::windows::{io::AsRawHandle, process::CommandExt},
    path::{Path, PathBuf},
    process::{Child, Command, Stdio},
    ptr, thread,
    time::{Duration, Instant},
};

use anyhow::{Context as _, Result, anyhow, bail};
use serde_json::Value;
use windows_sys::Win32::{
    Foundation::{CloseHandle, HANDLE},
    System::{
        Console::{AttachConsole, CTRL_BREAK_EVENT, FreeConsole, GenerateConsoleCtrlEvent},
        JobObjects::{
            AssignProcessToJobObject, CreateJobObjectW, JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
            JOBOBJECT_EXTENDED_LIMIT_INFORMATION, JobObjectExtendedLimitInformation, SetInformationJobObject,
        },
        Threading::{CREATE_NEW_PROCESS_GROUP, CREATE_NO_WINDOW},
    },
};

use crate::api::Api;

const SERVER: &str = "vinted-monitor.exe";
const EXAMPLE_CONFIG: &str = include_str!("../../config.example.json");
const DEFAULT_PORT: u16 = 8080;
/// Ports to try when another program already uses the configured one.
const SPARE_PORTS: u16 = 4;
const START_TIMEOUT: Duration = Duration::from_secs(20);
/// The hub allows itself five seconds to finish open requests.
const STOP_TIMEOUT: Duration = Duration::from_secs(7);

// --- Options ---

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Options {
    /// Folder for `config.json` and `hub-data.json`.
    pub data: Option<PathBuf>,
    /// Use the hub at this address and never start one.
    pub connect: Option<String>,
}

impl Options {
    pub fn parse(args: impl Iterator<Item = String>) -> Self {
        let mut options = Self::default();
        let mut args = args;
        while let Some(arg) = args.next() {
            match arg.as_str() {
                "--data" => options.data = args.next().map(PathBuf::from),
                "--connect" => options.connect = args.next(),
                _ => {}
            }
        }
        options
    }
}

// --- Store ---

/// The folder that holds `config.json` and `hub-data.json`.
#[derive(Clone, Debug, PartialEq)]
pub struct Store {
    dir: PathBuf,
}

impl Store {
    /// An existing store beside the app wins, so a folder shared with the command line hub keeps
    /// working. Otherwise the store lives in local app data, where it outlasts app updates.
    fn locate(options: &Options, exe_dir: &Path, local_app_data: Option<PathBuf>) -> Result<Self> {
        if let Some(dir) = &options.data {
            return Ok(Self { dir: std::path::absolute(dir)? });
        }
        for dir in beside(exe_dir) {
            if dir.join("config.json").is_file() || dir.join("hub-data.json").is_file() {
                return Ok(Self { dir });
            }
        }
        let base = local_app_data.context("LOCALAPPDATA is not set")?;
        Ok(Self { dir: base.join("vinted-monitor") })
    }

    fn config(&self) -> PathBuf {
        self.dir.join("config.json")
    }

    fn hub_data(&self) -> PathBuf {
        self.dir.join("hub-data.json")
    }

    fn log(&self) -> PathBuf {
        self.dir.join("vinted-monitor.log")
    }

    /// Creates the folder and a starter config. Existing files are never touched.
    fn prepare(&self) -> Result<()> {
        fs::create_dir_all(&self.dir).with_context(|| format!("create {}", self.dir.display()))?;
        match File::create_new(self.config()) {
            Ok(mut file) => io::Write::write_all(&mut file, EXAMPLE_CONFIG.as_bytes())?,
            Err(err) if err.kind() == io::ErrorKind::AlreadyExists => {}
            Err(err) => return Err(err).with_context(|| format!("create {}", self.config().display())),
        }
        Ok(())
    }

    /// The address set in `web_ui.listen`, as reached from this machine.
    fn address(&self) -> SocketAddr {
        let listen = fs::read_to_string(self.config())
            .ok()
            .and_then(|raw| serde_json::from_str::<Value>(&raw).ok())
            .and_then(|config| config["web_ui"]["listen"].as_str().map(str::to_owned));
        listen.and_then(|listen| local_address(&listen)).unwrap_or_else(|| loopback(DEFAULT_PORT))
    }
}

fn loopback(port: u16) -> SocketAddr {
    (Ipv4Addr::LOCALHOST, port).into()
}

/// Resolves a Go listen address. `:8080` and `0.0.0.0:8080` are reached over loopback.
fn local_address(listen: &str) -> Option<SocketAddr> {
    let (host, port) = listen.trim().rsplit_once(':')?;
    let port = port.parse().ok().filter(|port| *port != 0)?;
    match host.trim_matches(['[', ']']).parse::<IpAddr>() {
        Ok(ip) if !ip.is_unspecified() => Some((ip, port).into()),
        _ => Some(loopback(port)),
    }
}

/// The app's own folder and, when that is `bin`, the folder above it.
fn beside(exe_dir: &Path) -> Vec<PathBuf> {
    let mut dirs = vec![exe_dir.to_path_buf()];
    if exe_dir.file_name().is_some_and(|name| name.eq_ignore_ascii_case("bin")) {
        dirs.extend(exe_dir.parent().map(Path::to_path_buf));
    }
    dirs
}

fn find_server(exe_dir: &Path) -> Result<PathBuf> {
    let mut candidates = vec![exe_dir.join(SERVER), exe_dir.join("bin").join(SERVER)];
    if cfg!(any(debug_assertions, test)) {
        candidates.push(Path::new(env!("CARGO_MANIFEST_DIR")).join("../bin").join(SERVER));
    }
    candidates
        .into_iter()
        .find(|path| path.is_file())
        .with_context(|| format!("{SERVER} is missing. Keep it in the same folder as this app."))
}

// --- Hub ---

/// A reachable hub. Holds the process if this app started it.
pub struct Hub {
    pub addr: SocketAddr,
    _server: Option<Server>,
}

/// Attaches to a running hub, or starts one.
pub fn connect(options: &Options) -> Result<Hub> {
    if let Some(address) = &options.connect {
        let addr = address
            .to_socket_addrs()
            .with_context(|| format!("{address} is not a host:port address"))?
            .next()
            .with_context(|| format!("{address} was not found"))?;
        if !listening(addr) {
            bail!("No hub is running at {addr}");
        }
        Api::new(addr).probe()?;
        return Ok(Hub { addr, _server: None });
    }

    let exe = env::current_exe()?;
    let exe_dir = exe.parent().context("the app has no folder")?;
    let store = Store::locate(options, exe_dir, env::var_os("LOCALAPPDATA").map(PathBuf::from))?;
    store.prepare()?;

    let wanted = store.address();
    for offset in 0..=SPARE_PORTS {
        let Some(port) = wanted.port().checked_add(offset) else { break };
        let addr = SocketAddr::new(wanted.ip(), port);
        if !listening(addr) {
            let server = Server::start(&find_server(exe_dir)?, &store, addr, offset > 0)?;
            return Ok(Hub { addr, _server: Some(server) });
        }
        if Api::new(addr).probe().is_ok() {
            return Ok(Hub { addr, _server: None });
        }
    }
    bail!("port {} is used by another program", wanted.port())
}

/// Loopback answers at once when something listens. Windows takes seconds to refuse.
fn listening(addr: SocketAddr) -> bool {
    TcpStream::connect_timeout(&addr, Duration::from_millis(300)).is_ok()
}

/// The hub process this app started. Dropping it stops the process.
struct Server {
    child: Child,
    _job: Job,
}

impl Server {
    fn start(exe: &Path, store: &Store, addr: SocketAddr, moved: bool) -> Result<Self> {
        let log = File::create(store.log()).with_context(|| format!("create {}", store.log().display()))?;
        let mut command = Command::new(exe);
        command.arg("-web").arg("-config").arg(store.config()).arg("-hub-data").arg(store.hub_data());
        if moved {
            command.arg("-web-addr").arg(addr.to_string());
        }
        let child = command
            .current_dir(&store.dir)
            // This hub only listens on this machine, and the app does not send a token.
            .env_remove("VINTED_MONITOR_API_TOKEN")
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(log)
            .creation_flags(CREATE_NO_WINDOW | CREATE_NEW_PROCESS_GROUP)
            .spawn()
            .with_context(|| format!("start {}", exe.display()))?;
        let job = Job::holding(&child);
        let mut server = Self { child, _job: job };

        let (api, started) = (Api::new(addr), Instant::now());
        while started.elapsed() < START_TIMEOUT {
            if server.child.try_wait()?.is_some() {
                return Err(last_error(&store.log()));
            }
            if listening(addr) && api.probe().is_ok() {
                return Ok(server);
            }
            thread::sleep(Duration::from_millis(80));
        }
        bail!("the hub did not start in {} seconds", START_TIMEOUT.as_secs())
    }
}

impl Drop for Server {
    fn drop(&mut self) {
        interrupt(&self.child);
        let asked = Instant::now();
        while asked.elapsed() < STOP_TIMEOUT {
            if !matches!(self.child.try_wait(), Ok(None)) {
                return;
            }
            thread::sleep(Duration::from_millis(40));
        }
        _ = self.child.kill();
        _ = self.child.wait();
    }
}

/// Asks the process to stop, as Ctrl+Break would. It has a hidden console of its own, so this
/// app has to join that console to send the event.
fn interrupt(child: &Child) {
    // SAFETY: plain calls without pointers. A failure leaves the hub running until the timeout.
    unsafe {
        FreeConsole();
        if AttachConsole(child.id()) != 0 {
            GenerateConsoleCtrlEvent(CTRL_BREAK_EVENT, child.id());
            FreeConsole();
        }
    }
}

/// The hub ends a failed start with an `error: ...` line.
fn last_error(log: &Path) -> anyhow::Error {
    let text = fs::read_to_string(log).unwrap_or_default();
    match text.lines().rev().find_map(|line| line.strip_prefix("error: ")) {
        Some(message) => anyhow!("{message}"),
        None => anyhow!("the hub stopped. See {}", log.display()),
    }
}

/// Ends the hub with this app even if the app crashes or is killed.
struct Job(HANDLE);

// SAFETY: a job handle may be used and closed from any thread.
unsafe impl Send for Job {}

impl Job {
    fn holding(child: &Child) -> Self {
        // SAFETY: the limits outlive the call that reads them, and both handles are open.
        unsafe {
            let job = CreateJobObjectW(ptr::null(), ptr::null());
            let mut limits = JOBOBJECT_EXTENDED_LIMIT_INFORMATION::default();
            limits.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
            SetInformationJobObject(
                job,
                JobObjectExtendedLimitInformation,
                (&raw const limits).cast(),
                size_of_val(&limits) as u32,
            );
            AssignProcessToJobObject(job, child.as_raw_handle());
            Self(job)
        }
    }
}

impl Drop for Job {
    fn drop(&mut self) {
        // SAFETY: the handle is owned by this value and closed once.
        unsafe { CloseHandle(self.0) };
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::api::ProxyUpdate;

    fn scratch(name: &str) -> PathBuf {
        let dir = env::temp_dir().join(format!("vinted-monitor-test-{}-{name}", std::process::id()));
        _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    #[test]
    fn options_ignore_what_they_do_not_know() {
        let args = ["--verbose", "--data", "D:/hub", "--connect", "127.0.0.1:8085"].map(String::from);
        let options = Options::parse(args.into_iter());
        assert_eq!(options.data, Some("D:/hub".into()));
        assert_eq!(options.connect.as_deref(), Some("127.0.0.1:8085"));
    }

    #[test]
    fn listen_addresses_are_reached_over_loopback() {
        for listen in ["127.0.0.1:9000", ":9000", "0.0.0.0:9000", "localhost:9000", "[::]:9000"] {
            assert_eq!(local_address(listen), Some(loopback(9000)), "{listen}");
        }
        assert_eq!(local_address("nonsense"), None);
        assert_eq!(local_address("127.0.0.1:0"), None);
    }

    #[test]
    fn store_beside_the_app_wins_over_app_data() {
        let root = scratch("locate");
        let bin = root.join("bin");
        fs::create_dir_all(&bin).unwrap();
        let options = Options::default();
        let app_data = Some(root.join("local"));

        let store = Store::locate(&options, &bin, app_data.clone()).unwrap();
        assert_eq!(store.dir, root.join("local").join("vinted-monitor"));

        fs::write(root.join("hub-data.json"), "{}").unwrap();
        assert_eq!(Store::locate(&options, &bin, app_data.clone()).unwrap().dir, root);

        fs::write(bin.join("config.json"), "{}").unwrap();
        assert_eq!(Store::locate(&options, &bin, app_data).unwrap().dir, bin);
        fs::remove_dir_all(root).unwrap();
    }

    #[test]
    fn prepare_keeps_an_existing_config() {
        let store = Store { dir: scratch("prepare").join("new") };
        store.prepare().unwrap();
        assert_eq!(fs::read_to_string(store.config()).unwrap(), EXAMPLE_CONFIG);
        assert_eq!(store.address(), loopback(8080));

        fs::write(store.config(), r#"{"web_ui":{"listen":"127.0.0.1:9100"}}"#).unwrap();
        store.prepare().unwrap();
        assert_eq!(store.address(), loopback(9100));
        fs::remove_dir_all(store.dir.parent().unwrap()).unwrap();
    }

    /// Runs the real hub: `go build -o bin/vinted-monitor.exe ./cmd/vinted-monitor`, then
    /// `cargo test -- --include-ignored`. The only watch is off, so nothing is polled.
    #[test]
    #[ignore = "needs bin/vinted-monitor.exe"]
    fn hub_starts_stops_and_keeps_its_data() {
        let port = std::net::TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap().port();
        let dir = scratch("hub");
        let config = serde_json::json!({
            "web_ui": { "enabled": true, "listen": format!("127.0.0.1:{port}") },
            "proxies": { "mode": "direct", "urls": ["http://user:secret@127.0.0.1:9"] },
            "watches": [{ "name": "off", "market": "uk", "enabled": false }],
        });
        fs::write(dir.join("config.json"), config.to_string()).unwrap();
        let options = Options { data: Some(dir.clone()), connect: None };
        let saved_mode = || {
            let raw = fs::read_to_string(dir.join("config.json")).unwrap();
            serde_json::from_str::<Value>(&raw).unwrap()["proxies"].clone()
        };

        let hub = connect(&options).unwrap();
        assert_eq!(hub.addr, loopback(port));
        let api = Api::new(hub.addr);
        assert!(connect(&options).unwrap()._server.is_none(), "a second app joins the running hub");

        api.save_deal(&serde_json::json!({ "title": "Beta LT shell", "market": "uk", "listed_price": 95 })).unwrap();
        let current = api.books().unwrap().config.proxies;
        assert!(!current.on() && current.usable());
        let current = api.put_proxies(&ProxyUpdate::keep(&current, true)).unwrap().proxies;
        assert!(current.on());
        assert_eq!(saved_mode()["mode"], "proxy");
        assert_eq!(saved_mode()["urls"][0], "http://user:secret@127.0.0.1:9");

        let stopping = Instant::now();
        drop(hub);
        assert!(!listening(loopback(port)), "the hub stops with the app");
        assert!(stopping.elapsed() < STOP_TIMEOUT, "the hub was asked to stop, not killed");

        let hub = connect(&options).unwrap();
        let books = Api::new(hub.addr).books().unwrap();
        assert_eq!(books.deals[0].title, "Beta LT shell");
        assert!(books.config.proxies.on());
        drop(hub);
        fs::remove_dir_all(dir).unwrap();
    }
}
