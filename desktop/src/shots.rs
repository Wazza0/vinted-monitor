//! Saves a picture of every page, for checking the design and refreshing the docs:
//!
//! ```text
//! go run ./cmd/demo
//! cargo run --release --features screenshots -- --connect 127.0.0.1:8085 --shots out
//! ```

use std::{path::PathBuf, time::Duration};

use gpui::{App, WindowHandle};

use crate::desk::{Desk, Page};

pub fn run(window: WindowHandle<Desk>, dir: PathBuf, cx: &mut App) {
    cx.spawn(async move |cx| {
        let clock = cx.background_executor().clone();
        let wait = |secs| clock.timer(Duration::from_secs(secs));
        wait(10).await;
        for page in Page::ALL {
            _ = window.update(cx, |desk, _, cx| desk.go(page, cx));
            wait(2).await;
            let saved = window.update(cx, |_, window, _| {
                std::fs::create_dir_all(&dir)?;
                let file = dir.join(format!("{}.png", page.title().to_lowercase()));
                window.render_to_image()?.save(&file)?;
                anyhow::Ok(file)
            });
            match saved {
                Ok(Ok(file)) => println!("{}", file.display()),
                Ok(Err(err)) | Err(err) => eprintln!("{}: {err:#}", page.title()),
            }
        }
        cx.update(|cx| cx.quit());
    })
    .detach();
}
