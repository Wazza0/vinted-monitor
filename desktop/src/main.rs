//! Native Windows app for vinted-monitor. It starts or joins the local hub and shows it live.

#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

#[cfg(not(windows))]
compile_error!("the desktop app is for Windows. Use the web hub on other systems.");

mod api;
mod backend;
mod desk;
mod format;
mod link;
mod pages;
mod photos;
mod shell;
#[cfg(feature = "screenshots")]
mod shots;
mod stream;
mod ui;

use futures::channel::mpsc;
use gpui::{App, Bounds, KeyBinding, TitlebarOptions, WindowBounds, WindowOptions, prelude::*, px, size};

use crate::{backend::Options, desk::Desk, link::Link};

fn main() {
    let (events, inbox) = mpsc::unbounded();
    let link = Link::new(Options::parse(std::env::args().skip(1)), events);
    let window_link = link.clone();

    gpui_platform::application().run(move |cx: &mut App| {
        cx.bind_keys([KeyBinding::new("tab", shell::Next, None), KeyBinding::new("shift-tab", shell::Previous, None)]);
        cx.on_window_closed(|cx, _| cx.quit()).detach();
        let options = WindowOptions {
            window_bounds: Some(WindowBounds::Windowed(Bounds::centered(None, size(px(1480.), px(920.)), cx))),
            window_min_size: Some(size(px(1080.), px(640.))),
            titlebar: Some(TitlebarOptions {
                title: Some("vinted-monitor".into()),
                appears_transparent: true,
                ..Default::default()
            }),
            ..Default::default()
        };
        let window = cx.open_window(options, move |_, cx| cx.new(|cx| Desk::new(window_link, inbox, cx)));
        #[cfg(feature = "screenshots")]
        if let Some(dir) = std::env::args().skip_while(|arg| arg != "--shots").nth(1) {
            cx.spawn(async move |cx| {
                if let Ok(window) = window.await {
                    cx.update(|cx| shots::run(window, dir.into(), cx));
                }
            })
            .detach();
            return;
        }
        window.detach_and_log_err(cx);
        cx.activate(true);
    });

    // The window is gone by now. Stop the hub if this app started it.
    link.stop();
}
