//! Keeps the app in step with the hub. One thread polls it, another follows the match stream.

use std::{
    net::{Shutdown, TcpStream},
    sync::{
        Arc, Mutex, MutexGuard,
        atomic::{AtomicU64, Ordering},
        mpsc::{self, RecvTimeoutError},
    },
    thread,
    time::{Duration, Instant},
};

use futures::channel::mpsc::UnboundedSender;

use crate::{
    api::{self, Api, Books, Match, State},
    backend::{self, Hub, Options},
};

const POLL_EVERY: Duration = Duration::from_secs(2);
/// Deals, stock and orders can also change in the browser, so read them again now and then.
const BOOKS_EVERY: Duration = Duration::from_secs(10);

pub enum Event {
    Online(Api),
    Offline(String),
    State(State),
    Books(Box<Books>),
    Matches(Vec<Match>),
}

/// Cheap to clone. All clones share one connection.
#[derive(Clone)]
pub struct Link(Arc<Shared>);

struct Shared {
    options: Options,
    events: UnboundedSender<Event>,
    /// Goes up on every start and stop, which tells older threads to finish.
    generation: AtomicU64,
    hub: Mutex<Option<Hub>>,
    socket: Mutex<Option<TcpStream>>,
    refresh: Mutex<Option<mpsc::Sender<()>>>,
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
}

impl Link {
    pub fn new(options: Options, events: UnboundedSender<Event>) -> Self {
        Self(Arc::new(Shared {
            options,
            events,
            generation: AtomicU64::new(0),
            hub: Mutex::new(None),
            socket: Mutex::new(None),
            refresh: Mutex::new(None),
        }))
    }

    /// Finds or starts the hub, then follows it.
    pub fn start(&self) {
        let generation = self.next_generation();
        let link = self.clone();
        thread::spawn(move || link.run(generation));
    }

    /// Lets go of the hub, and stops it if this app started it. Waits until it is gone.
    pub fn stop(&self) {
        self.next_generation();
        // The hub waits for open streams before it exits, so close ours first.
        if let Some(socket) = lock(&self.0.socket).take() {
            _ = socket.shutdown(Shutdown::Both);
        }
        let hub = lock(&self.0.hub).take();
        drop(hub);
    }

    /// Reads everything again now instead of at the next poll.
    pub fn refresh(&self) {
        if let Some(refresh) = &*lock(&self.0.refresh) {
            _ = refresh.send(());
        }
    }

    fn next_generation(&self) -> u64 {
        self.0.generation.fetch_add(1, Ordering::SeqCst) + 1
    }

    fn current(&self, generation: u64) -> bool {
        self.0.generation.load(Ordering::SeqCst) == generation
    }

    fn send(&self, generation: u64, event: Event) {
        if self.current(generation) {
            _ = self.0.events.unbounded_send(event);
        }
    }

    fn run(&self, generation: u64) {
        let previous = lock(&self.0.hub).take();
        drop(previous);
        let hub = match backend::connect(&self.0.options) {
            Ok(hub) => hub,
            Err(err) => return self.send(generation, Event::Offline(format!("{err:#}"))),
        };
        let api = Api::new(hub.addr);
        {
            let mut slot = lock(&self.0.hub);
            if !self.current(generation) {
                return; // Closed while starting. Dropping the hub stops it.
            }
            *slot = Some(hub);
        }
        self.send(generation, Event::Online(api.clone()));

        let (link, stream_api) = (self.clone(), api.clone());
        thread::spawn(move || link.follow(generation, &stream_api));
        self.poll(generation, &api);
    }

    fn poll(&self, generation: u64, api: &Api) {
        let (refresh, asked) = mpsc::channel();
        *lock(&self.0.refresh) = Some(refresh);
        let mut misses = 0;
        let mut read_books: Option<Instant> = None;
        while self.current(generation) {
            match api.state() {
                Ok(state) => {
                    misses = 0;
                    self.send(generation, Event::State(state));
                }
                Err(_) => misses += 1,
            }
            if misses == 2 {
                self.send(generation, Event::Offline("The hub stopped".into()));
                self.next_generation();
                return;
            }
            if read_books.is_none_or(|at| at.elapsed() >= BOOKS_EVERY)
                && let Ok(books) = api.books()
            {
                read_books = Some(Instant::now());
                self.send(generation, Event::Books(Box::new(books)));
            }
            match asked.recv_timeout(POLL_EVERY) {
                Ok(()) => read_books = None,
                Err(RecvTimeoutError::Timeout) => {}
                Err(RecvTimeoutError::Disconnected) => return,
            }
        }
    }

    fn follow(&self, generation: u64, api: &Api) {
        while self.current(generation) {
            if let Ok(socket) = api.events() {
                *lock(&self.0.socket) = socket.try_clone().ok();
                // Reading the backlog after the stream opens leaves no gap. Repeats are merged.
                let backlog = || {
                    if let Ok(matches) = api.matches() {
                        self.send(generation, Event::Matches(matches));
                    }
                };
                _ = api::read_events(socket, backlog, |found| self.send(generation, Event::Matches(vec![found])));
            }
            thread::sleep(Duration::from_secs(1));
        }
    }
}
