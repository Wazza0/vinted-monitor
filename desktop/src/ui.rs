//! Colours, icons and the small widgets every page shares. The palette is the web hub's dark theme.

use std::sync::Arc;

use gpui::{
    AnyElement, App, Background, BoxShadow, Div, ElementId, FontFeatures, FontWeight, Hsla, ObjectFit, Pixels,
    RenderImage, Role, SharedString, Stateful, Svg, Toggled, UniformListScrollHandle, div, hsla, img,
    linear_color_stop, linear_gradient, prelude::*, px, rgb, rgba, svg,
};

use crate::photos::TALL;

// --- Palette ---

macro_rules! palette {
    ($($name:ident = $value:expr;)*) => { $(pub fn $name() -> Hsla { $value.into() })* };
}

palette! {
    canvas = rgb(0x0c1116);
    text = rgb(0xf0f3f5);
    text_2 = rgb(0xb4bec3);
    text_3 = rgb(0xa3afb5);
    accent = rgb(0x52cdc2);
    accent_solid = rgb(0x0b7f86);
    accent_hover = rgb(0x0d8f97);
    good = rgb(0x5ccb8b);
    bad = rgb(0xf2857d);
    warn = rgb(0xe6b450);
    line = white(0.09);
    rim = white(0.10);
    rim_strong = white(0.20);
    control = white(0.06);
    control_hover = white(0.11);
    well = hsla(0., 0., 0., 0.22);
    photo_tint = rgba(0x0a0f13b8);
    photo_good = rgb(0x93f0bd);
    photo_good_tint = rgba(0x0a3e2ae0);
    photo_bad = rgb(0xffc2bc);
    photo_bad_tint = rgba(0x5c1a18e0);
}

pub fn white(alpha: f32) -> Hsla {
    hsla(0., 0., 1., alpha)
}

fn fade(top: impl Into<Hsla>, bottom: impl Into<Hsla>) -> Background {
    linear_gradient(180., linear_color_stop(top, 0.), linear_color_stop(bottom, 1.))
}

/// The lit pill behind the active page and the active segment.
fn capsule() -> Background {
    fade(rgba(0x68e2d740), rgba(0x45bfb51f))
}

/// Segoe UI Variable came with Windows 11. Windows 10 has the older Segoe UI.
pub fn font_family(cx: &App) -> SharedString {
    let installed = cx.text_system().all_font_names();
    ["Segoe UI Variable Text", "Segoe UI Variable"]
        .into_iter()
        .find(|name| installed.iter().any(|font| font == name))
        .unwrap_or("Segoe UI")
        .into()
}

/// Keeps digits the same width, so live numbers do not jitter.
pub fn steady_digits() -> FontFeatures {
    FontFeatures(Arc::new(vec![("tnum".into(), 1)]))
}

// --- Icons ---

macro_rules! icons {
    ($($name:ident = $body:literal;)*) => {
        #[derive(Clone, Copy, Debug, PartialEq)]
        pub enum Icon { $($name),* }

        impl Icon {
            fn source(self) -> &'static [u8] {
                match self {
                    $(Self::$name => concat!(
                        r##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="#fff" "##,
                        r##"stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">"##, $body, "</svg>",
                    ).as_bytes(),)*
                }
            }
        }
    };
}

// The same shapes as internal/webui/assets/icons.svg.
icons! {
    Live = r#"<path d="M3 12h4l3-8 4 16 3-8h4"/>"#;
    Watches = r#"<path d="M2.500 12S6 5.500 12 5.500 21.500 12 21.500 12 18 18.500 12 18.500 2.500 12 2.500 12Z"/><circle cx="12" cy="12" r="3"/>"#;
    Bookmark = r#"<path d="M6.500 4h11v16L12 16l-5.500 4Z"/>"#;
    Inventory = r#"<path d="M12 9V7.800a2.300 2.300 0 1 0-2.300-2.300M12 9 2.800 15.800c-.8.6-.4 1.700.6 1.700h17.200c1 0 1.400-1.100.6-1.700Z"/>"#;
    Orders = r#"<path d="M2.500 6.500h11v10h-11zM13.500 10h4l4 3.500v3h-8"/><circle cx="7" cy="17.500" r="1.800"/><circle cx="17" cy="17.500" r="1.800"/>"#;
    Proxies = r#"<circle cx="12" cy="5.500" r="2.300"/><circle cx="5.500" cy="18" r="2.300"/><circle cx="18.500" cy="18" r="2.300"/><path d="M12 7.800v4.200M12 12l-5 4.200M12 12l5 4.200"/>"#;
    Check = r#"<path d="m5 12.500 4.500 4.500L19 7.500"/>"#;
    Cross = r#"<path d="m6.500 6.500 11 11M17.500 6.500l-11 11"/>"#;
    External = r#"<path d="M13.500 4.500h6v6M19.500 4.500l-9 9M10 6H4.500v13.500H18V14"/>"#;
    Pause = r#"<path d="M8.500 5.500v13M15.500 5.500v13"/>"#;
    Play = r#"<path d="M8 5.500v13l10.500-6.500Z"/>"#;
    Paste = r#"<path d="M9 5H5.500v15h13V5H15M9 3.500h6v3H9z"/>"#;
    Refresh = r#"<path d="M19.500 12a7.500 7.500 0 1 1-2.200-5.300L19.500 9M19.500 4.500V9H15"/>"#;
    Photo = r#"<path d="M4 5h16v14H4zM4 16l5-5 4 4 2.500-2.500L20 17"/><circle cx="15" cy="9" r="1.300"/>"#;
}

impl Icon {
    pub fn draw(self, size: f32, color: Hsla) -> Svg {
        svg().data(self.source()).size(px(size)).flex_none().text_color(color)
    }
}

/// The white pulse on teal from the web hub.
pub fn logo() -> Div {
    div()
        .flex()
        .flex_none()
        .items_center()
        .justify_center()
        .size(px(26.))
        .rounded(px(7.))
        .bg(accent_solid())
        .child(Icon::Live.draw(17., white(1.)))
}

// --- Surfaces ---

pub fn glass() -> Div {
    div().border_1().border_color(rim()).rounded(px(14.)).bg(fade(white(0.075), white(0.035)))
}

/// A soft light behind the glass, a third as bright at `reach`. Centre it with `left` and `top`.
pub fn glow(color: u32, reach: f32) -> Div {
    // gpui blurs by standard deviation, so a small blur on a wide disc keeps the middle bright.
    let radius = px(reach * 0.8);
    let light = BoxShadow::new(px(0.), px(0.), rgba(color).into()).blur_radius(px(reach * 0.43));
    div().absolute().size(radius * 2.).ml(-radius).mt(-radius).rounded_full().shadow(vec![light])
}

pub fn toast(text: SharedString, failed: bool) -> Div {
    let (icon, color) = if failed { (Icon::Cross, bad()) } else { (Icon::Check, good()) };
    div()
        .flex()
        .items_center()
        .gap(px(9.))
        .max_w(px(620.))
        .px(px(16.))
        .py(px(10.))
        .rounded(px(14.))
        .border_1()
        .border_color(rim_strong())
        .bg(rgb(0x1b252c))
        .shadow(vec![BoxShadow::new(px(0.), px(12.), hsla(0., 0., 0., 0.45)).blur_radius(px(36.))])
        .child(icon.draw(16., color))
        .child(div().min_w_0().child(text))
}

/// A thin position marker, drawn over the right edge of a list.
pub fn scroll_marker(scroll: &UniformListScrollHandle) -> Option<Div> {
    let handle = scroll.0.borrow().base_handle.clone();
    let (view, hidden) = (handle.bounds().size.height, handle.max_offset().y);
    if hidden <= px(1.) || view <= px(1.) {
        return None;
    }
    let size = (view * (view / (view + hidden))).max(px(36.));
    let top = (view - size) * (-handle.offset().y / hidden).clamp(0., 1.);
    Some(div().absolute().top(top).right(px(2.)).w(px(4.)).h(size).rounded_full().bg(white(0.22)))
}

// --- Controls ---

fn pressable(id: impl Into<ElementId>, label: SharedString) -> Stateful<Div> {
    div()
        .id(id)
        .role(Role::Button)
        .aria_label(label)
        .tab_index(0)
        .flex()
        .flex_none()
        .items_center()
        .justify_center()
        .border_1()
        .cursor_pointer()
}

pub fn button(id: impl Into<ElementId>, label: impl Into<SharedString>, icon: Option<Icon>) -> Stateful<Div> {
    filled(id, label.into(), icon, control(), control_hover())
}

pub fn primary(id: impl Into<ElementId>, label: impl Into<SharedString>, icon: Option<Icon>) -> Stateful<Div> {
    filled(id, label.into(), icon, accent_solid(), accent_hover())
}

fn filled(id: impl Into<ElementId>, label: SharedString, icon: Option<Icon>, fill: Hsla, hover: Hsla) -> Stateful<Div> {
    pressable(id, label.clone())
        .gap(px(7.))
        .h(px(32.))
        .px(px(12.))
        .rounded(px(9.))
        .border_color(rim())
        .bg(fill)
        .text_color(text())
        .font_weight(FontWeight::SEMIBOLD)
        .hover(move |style| style.bg(hover))
        .active(move |style| style.bg(fill))
        .focus_visible(|style| style.border_color(accent()))
        .children(icon.map(|icon| icon.draw(15., text_2())))
        .child(label)
}

/// The track that holds a row of [`segment`]s.
pub fn segments() -> Div {
    div().flex().flex_none().p(px(3.)).gap(px(2.)).rounded(px(10.)).border_1().border_color(line()).bg(well())
}

pub fn segment(id: impl Into<ElementId>, label: impl Into<SharedString>, active: bool) -> Stateful<Div> {
    let label = label.into();
    pressable(id, label.clone())
        .aria_toggled(if active { Toggled::True } else { Toggled::False })
        .h(px(26.))
        .px(px(12.))
        .rounded(px(7.))
        .border_color(gpui::transparent_black())
        .text_color(text_2())
        .focus_visible(|style| style.border_color(accent()))
        .map(|this| {
            if active {
                this.bg(capsule()).border_color(rgba(0x78e6dc33)).text_color(text()).font_weight(FontWeight::SEMIBOLD)
            } else {
                this.hover(|style| style.bg(control()).text_color(text()))
            }
        })
        .child(label)
}

pub fn switch(id: impl Into<ElementId>, label: impl Into<SharedString>, on: bool) -> Stateful<Div> {
    pressable(id, label.into())
        .role(Role::Switch)
        .aria_toggled(if on { Toggled::True } else { Toggled::False })
        .justify_start()
        .w(px(38.))
        .h(px(22.))
        .px(px(2.))
        .rounded_full()
        .border_color(rim())
        .bg(if on { accent_solid() } else { control() })
        .focus_visible(|style| style.border_color(accent()))
        .child(div().size(px(16.)).rounded_full().bg(white(if on { 1. } else { 0.65 })).when(on, |this| this.ml_auto()))
}

pub fn nav_item(page: &'static str, icon: Icon, active: bool, badge: usize, urgent: bool) -> Stateful<Div> {
    pressable(page, page.into())
        .justify_start()
        .w_full()
        .h(px(36.))
        .px(px(11.))
        .gap(px(11.))
        .rounded_full()
        .border_color(gpui::transparent_black())
        .text_color(text_2())
        .focus_visible(|style| style.border_color(accent()))
        .map(|this| {
            if active {
                this.bg(capsule()).border_color(rgba(0x78e6dc33)).text_color(text()).font_weight(FontWeight::SEMIBOLD)
            } else {
                this.hover(|style| style.bg(control()).text_color(text()))
            }
        })
        .child(icon.draw(17., if active { accent() } else { text_2() }))
        .child(page)
        .when(badge > 0, |this| {
            this.child(
                div()
                    .ml_auto()
                    .px(px(7.))
                    .rounded_full()
                    .bg(if urgent { warn().opacity(0.14) } else { control() })
                    .text_color(if urgent { warn() } else { text_2() })
                    .text_size(px(12.))
                    .child(badge.to_string()),
            )
        })
}

// --- Values ---

#[derive(Clone, Copy, PartialEq)]
pub enum Tone {
    Good,
    Warn,
    Bad,
    Idle,
}

impl Tone {
    pub fn color(self) -> Hsla {
        match self {
            Self::Good => good(),
            Self::Warn => warn(),
            Self::Bad => bad(),
            Self::Idle => text_3(),
        }
    }

    /// Green for a gain, red for a loss.
    pub fn of(value: Option<f64>) -> Self {
        match value {
            Some(value) if value > 0.0 => Self::Good,
            Some(value) if value < 0.0 => Self::Bad,
            _ => Self::Idle,
        }
    }
}

pub fn dot(tone: Tone) -> Div {
    div().flex_none().size(px(7.)).rounded_full().bg(tone.color())
}

pub fn status(label: impl Into<SharedString>, tone: Tone) -> Div {
    div()
        .flex()
        .min_w_0()
        .items_center()
        .gap(px(8.))
        .child(dot(tone))
        .child(div().min_w_0().truncate().child(label.into()))
}

pub fn stats(cells: Vec<(&'static str, String, Hsla)>) -> Div {
    glass().flex().flex_none().children(cells.into_iter().enumerate().map(|(i, (label, value, color))| {
        div()
            .flex_1()
            .min_w_0()
            .px(px(16.))
            .py(px(10.))
            .when(i > 0, |this| this.border_l_1().border_color(line()))
            .child(div().text_size(px(12.5)).text_color(text_2()).child(label))
            .child(
                div()
                    .truncate()
                    .text_size(px(21.))
                    .line_height(px(28.))
                    .font_weight(FontWeight::SEMIBOLD)
                    .text_color(color)
                    .child(value),
            )
    }))
}

/// A small label that stays readable on top of a photo.
pub fn photo_pill(label: String, color: Hsla, tint: Hsla) -> Div {
    div()
        .absolute()
        .px(px(9.))
        .py(px(1.))
        .rounded_full()
        .border_1()
        .border_color(white(0.18))
        .bg(tint)
        .text_color(color)
        .font_weight(FontWeight::SEMIBOLD)
        .child(label)
}

/// A listing photo with its top and bottom corner radius.
pub fn picture(photo: Option<Arc<RenderImage>>, width: Pixels, top: f32, bottom: f32) -> AnyElement {
    let height = width * TALL;
    match photo {
        Some(photo) => img(photo)
            .flex_none()
            .w(width)
            .h(height)
            .rounded_t(px(top))
            .rounded_b(px(bottom))
            .object_fit(ObjectFit::Fill)
            .into_any_element(),
        None => div()
            .flex()
            .flex_none()
            .items_center()
            .justify_center()
            .w(width)
            .h(height)
            .rounded_t(px(top))
            .rounded_b(px(bottom))
            .bg(white(0.04))
            .child(Icon::Photo.draw((height / px(1.) * 0.4).min(28.), white(0.22)))
            .into_any_element(),
    }
}

pub fn centred() -> Div {
    div().flex().flex_1().flex_col().items_center().justify_center().gap(px(14.)).text_color(text_2())
}

// --- Tables ---

pub enum Width {
    /// A share of the space that fixed columns leave.
    Share(f32),
    Fixed(f32),
}

pub struct Column {
    pub title: &'static str,
    pub width: Width,
    /// Numbers line up on the right.
    pub right: bool,
}

pub const fn share(title: &'static str, parts: f32) -> Column {
    Column { title, width: Width::Share(parts), right: false }
}

pub const fn fixed(title: &'static str, width: f32) -> Column {
    Column { title, width: Width::Fixed(width), right: false }
}

pub const fn number(title: &'static str, width: f32) -> Column {
    Column { title, width: Width::Fixed(width), right: true }
}

pub fn table_row(columns: &'static [Column], cells: Vec<AnyElement>) -> Div {
    div().flex().w_full().items_center().px(px(16.)).gap(px(16.)).children(columns.iter().zip(cells).map(
        |(column, cell)| {
            div()
                .flex()
                .items_center()
                .min_w_0()
                .when(column.right, |this| this.justify_end())
                .map(|this| match column.width {
                    Width::Share(parts) => this.flex_basis(px(0.)).flex_grow(parts).flex_shrink_1(),
                    Width::Fixed(width) => this.flex_none().w(px(width)),
                })
                .child(cell)
        },
    ))
}

pub fn table_head(columns: &'static [Column]) -> Div {
    let titles = columns.iter().map(|column| column.title.into_any_element()).collect();
    table_row(columns, titles).flex_none().h(px(36.)).text_size(px(12.5)).text_color(text_2())
}
