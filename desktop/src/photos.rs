//! Downloads listing photos on worker threads and keeps the recent ones as small thumbnails.

use std::{
    collections::HashMap,
    sync::{Arc, Mutex, mpsc},
    thread,
    time::Duration,
};

use anyhow::{Context, Result};
use futures::channel::mpsc::UnboundedSender;
use gpui::{App, Image, ImageFormat, RenderImage, SvgRenderer};
use image::{DynamicImage, Frame, RgbaImage, imageops::FilterType};
use smallvec::smallvec;

const WORKERS: usize = 4;
/// About half a megabyte each, so this caps the cache near 100 MB.
const KEEP: usize = 200;
const WIDTH: u32 = 380;
const HEIGHT: u32 = 400;
/// Every photo is cropped to this shape, so it fills its box exactly.
pub const TALL: f32 = HEIGHT as f32 / WIDTH as f32;

pub type Loaded = (String, Option<Arc<RenderImage>>);

struct Photo {
    /// `None` while loading, and for good if the photo failed.
    image: Option<Arc<RenderImage>>,
    used: u64,
}

pub struct Photos {
    photos: HashMap<String, Photo>,
    jobs: mpsc::Sender<String>,
    clock: u64,
}

impl Photos {
    pub fn new(svg: SvgRenderer, done: UnboundedSender<Loaded>) -> Self {
        let (jobs, queue) = mpsc::channel::<String>();
        let queue = Arc::new(Mutex::new(queue));
        let agent: ureq::Agent = ureq::Agent::config_builder()
            .timeout_global(Some(Duration::from_secs(20)))
            .tls_config(
                ureq::tls::TlsConfig::builder()
                    .provider(ureq::tls::TlsProvider::NativeTls)
                    .root_certs(ureq::tls::RootCerts::PlatformVerifier)
                    .build(),
            )
            .build()
            .into();
        for _ in 0..WORKERS {
            let (queue, agent, svg, done) = (queue.clone(), agent.clone(), svg.clone(), done.clone());
            thread::spawn(move || {
                loop {
                    let next = queue.lock().map(|queue| queue.recv());
                    let Ok(Ok(url)) = next else { return };
                    let image = load(&agent, &svg, &url).ok();
                    if done.unbounded_send((url, image)).is_err() {
                        return;
                    }
                }
            });
        }
        Self { photos: HashMap::new(), jobs, clock: 0 }
    }

    /// Returns the photo if it is ready, and starts loading it if it is new.
    pub fn get(&mut self, url: &str) -> Option<Arc<RenderImage>> {
        self.clock += 1;
        if let Some(photo) = self.photos.get_mut(url) {
            photo.used = self.clock;
            return photo.image.clone();
        }
        if url.starts_with("https://") || url.starts_with("http://") {
            self.photos.insert(url.to_owned(), Photo { image: None, used: self.clock });
            _ = self.jobs.send(url.to_owned());
        }
        None
    }

    pub fn loaded(&mut self, (url, image): Loaded, cx: &mut App) {
        if let Some(photo) = self.photos.get_mut(&url) {
            photo.image = image;
        }
        while self.photos.len() > KEEP {
            let oldest = self.photos.iter().min_by_key(|(_, photo)| photo.used).map(|(url, _)| url.clone());
            let Some(photo) = oldest.and_then(|url| self.photos.remove(&url)) else { break };
            if let Some(image) = photo.image {
                cx.drop_image(image, None); // Frees the copy on the GPU too.
            }
        }
    }
}

fn load(agent: &ureq::Agent, svg: &SvgRenderer, url: &str) -> Result<Arc<RenderImage>> {
    let bytes = agent.get(url).call()?.body_mut().read_to_vec()?;
    if bytes.trim_ascii_start().starts_with(b"<svg") {
        let drawn = Image::from_bytes(ImageFormat::Svg, bytes).to_image_data(svg.clone())?;
        let size = drawn.size(0);
        let pixels = drawn.as_bytes(0).unwrap_or_default().to_vec();
        let drawn = RgbaImage::from_raw(size.width.into(), size.height.into(), pixels).context("bad drawing")?;
        return Ok(thumbnail(drawn.into()));
    }
    let mut photo = image::load_from_memory(&bytes)?.into_rgba8();
    for pixel in photo.as_chunks_mut::<4>().0 {
        pixel.swap(0, 2); // gpui draws BGRA.
    }
    Ok(thumbnail(photo.into()))
}

fn thumbnail(photo: DynamicImage) -> Arc<RenderImage> {
    let pixels = photo.resize_to_fill(WIDTH, HEIGHT, FilterType::Triangle).into_rgba8();
    Arc::new(RenderImage::new(smallvec![Frame::new(pixels)]))
}
