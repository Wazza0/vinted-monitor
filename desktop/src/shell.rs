//! The window frame: sidebar, connection card, top bar and toast.

use gpui::{
    AnyElement, Context, Div, FontWeight, Render, Stateful, Window, WindowControlArea, actions, div, prelude::*, px,
};

use crate::{
    desk::{Desk, Page, Status},
    format,
    ui::{self, Icon, Tone},
};

actions!(desk, [Next, Previous]);

pub const SIDEBAR: f32 = 214.;
pub const EDGE: f32 = 10.;
pub const GAP: f32 = 12.;

impl Render for Desk {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let view = window.viewport_size();
        let content = match &self.status {
            Status::Online => self.page_view(window, cx),
            _ => self.waiting_view(cx),
        };
        div()
            .relative()
            .size_full()
            .overflow_hidden()
            .bg(ui::canvas())
            .font_family(ui::font_family(cx))
            .font_features(ui::steady_digits())
            .text_size(px(13.5))
            .line_height(px(20.))
            .text_color(ui::text())
            .on_action(|_: &Next, window, cx| window.focus_next(cx))
            .on_action(|_: &Previous, window, cx| window.focus_prev(cx))
            .child(ui::glow(0x189e9a7c, 345.).left(view.width * -0.08).top(view.height * -0.06))
            .child(ui::glow(0x5854dc5d, 335.).left(px(0.)).top(view.height * 1.08))
            .child(ui::glow(0x3a60c85d, 380.).left(view.width * 1.04).top(view.height * -0.14))
            .child(ui::glow(0x1280844a, 360.).left(view.width * 0.92).top(view.height * 1.16))
            .child(div().flex().size_full().p(px(EDGE)).gap(px(GAP)).child(self.sidebar(cx)).child(
                div().flex().flex_col().flex_1().min_w_0().gap(px(GAP)).child(self.top_bar(window, cx)).child(content),
            ))
            .children(self.toast.as_ref().map(|toast| {
                div()
                    .absolute()
                    .bottom(px(26.))
                    .left_0()
                    .w_full()
                    .flex()
                    .justify_center()
                    .child(ui::toast(toast.text.clone(), toast.failed))
            }))
    }
}

impl Desk {
    fn sidebar(&self, cx: &mut Context<Self>) -> Div {
        let counts = &self.state.hub_counts;
        ui::glass()
            .flex()
            .flex_col()
            .flex_none()
            .w(px(SIDEBAR))
            .h_full()
            .p(px(9.))
            .gap(px(2.))
            .rounded(px(18.))
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap(px(10.))
                    .px(px(8.))
                    .pt(px(5.))
                    .pb(px(12.))
                    .font_weight(FontWeight::BOLD)
                    .window_control_area(WindowControlArea::Drag)
                    .child(ui::logo())
                    .child("vinted-monitor"),
            )
            .children(Page::ALL.map(|page| {
                let (badge, urgent) = match page {
                    Page::Deals => (counts.open_deals, false),
                    Page::Inventory => (counts.needs_cost, true),
                    Page::Orders => (counts.to_ship, true),
                    _ => (0, false),
                };
                ui::nav_item(page.title(), page.icon(), page == self.page, badge, urgent)
                    .on_click(cx.listener(move |this, _, _, cx| this.go(page, cx)))
            }))
            .child(div().flex_1())
            .child(
                ui::button("web-hub", "Open Web Hub", Some(Icon::External))
                    .w_full()
                    .mb(px(8.))
                    .on_click(cx.listener(|this, _, _, cx| this.open_web_hub(cx))),
            )
            .child(self.connection_card(cx))
    }

    /// The one-click Direct or Proxy switch, with what it does to health, speed and latency.
    fn connection_card(&self, cx: &mut Context<Self>) -> Div {
        let proxied = self.proxied();
        let (health, tone) = match self.pool() {
            _ if !proxied => ("Off".into(), Tone::Idle),
            Some((healthy, total)) => {
                let tone = match healthy {
                    0 => Tone::Bad,
                    _ if healthy < total => Tone::Warn,
                    _ => Tone::Good,
                };
                (format!("{healthy}/{total} healthy"), tone)
            }
            None => (format::NONE.into(), Tone::Idle),
        };
        let figure = |label: &'static str, value: String, tone: Tone| {
            div().flex().justify_between().px(px(4.)).child(div().text_color(ui::text_2()).child(label)).child(
                div()
                    .font_weight(FontWeight::SEMIBOLD)
                    .text_color(if tone == Tone::Idle { ui::text() } else { tone.color() })
                    .child(value),
            )
        };
        let mode = |id, label, on: bool| {
            ui::segment(id, label, proxied == on)
                .flex_1()
                .on_click(cx.listener(move |this, _, _, cx| this.set_proxied(on, cx)))
        };
        div()
            .flex()
            .flex_col()
            .gap(px(5.))
            .p(px(9.))
            .rounded(px(12.))
            .border_1()
            .border_color(ui::line())
            .bg(ui::white(0.035))
            .child(ui::segments().mb(px(4.)).child(mode("direct", "Direct", false)).child(mode("proxy", "Proxy", true)))
            .child(figure("Pool", health, tone))
            .child(figure("Cadence", format::duration(self.cadence_ms()), Tone::Idle))
            .child(figure("Latency", format::duration(self.latency_ms()), Tone::Idle))
    }

    fn top_bar(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let (label, tone) = match self.status {
            Status::Starting => ("Starting", Tone::Idle),
            Status::Online => ("Connected", Tone::Good),
            Status::Offline(_) => ("Offline", Tone::Bad),
        };
        ui::glass()
            .flex()
            .flex_none()
            .items_center()
            .h(px(50.))
            .rounded(px(16.))
            .child(
                // Everything left of the buttons moves the window.
                div()
                    .flex()
                    .flex_1()
                    .h_full()
                    .items_center()
                    .gap(px(12.))
                    .px(px(18.))
                    .window_control_area(WindowControlArea::Drag)
                    .child(div().text_size(px(17.)).font_weight(FontWeight::BOLD).child(self.page.title()))
                    .child(ui::status(label, tone).text_color(ui::text_2())),
            )
            .children(self.page_actions(cx))
            .child(
                div()
                    .flex()
                    .px(px(8.))
                    .child(caption("minimise", "\u{e921}", WindowControlArea::Min))
                    .child(caption(
                        "maximise",
                        if window.is_maximized() { "\u{e923}" } else { "\u{e922}" },
                        WindowControlArea::Max,
                    ))
                    .child(caption("close", "\u{e8bb}", WindowControlArea::Close)),
            )
    }

    /// Shown until the hub answers.
    fn waiting_view(&self, cx: &mut Context<Self>) -> AnyElement {
        let Status::Offline(reason) = &self.status else {
            return ui::centred().child("Starting").into_any_element();
        };
        ui::centred()
            .child(div().max_w(px(560.)).text_center().text_color(ui::text()).child(reason.clone()))
            .child(
                ui::primary("retry", "Start again", Some(Icon::Refresh))
                    .on_click(cx.listener(|this, _, _, cx| this.retry(cx))),
            )
            .into_any_element()
    }
}

/// A window button. Windows itself handles the click.
fn caption(id: &'static str, glyph: &'static str, area: WindowControlArea) -> Stateful<Div> {
    let close = matches!(area, WindowControlArea::Close);
    div()
        .id(id)
        .flex()
        .items_center()
        .justify_center()
        .w(px(42.))
        .h(px(34.))
        .rounded(px(9.))
        .font_family("Segoe MDL2 Assets")
        .text_size(px(10.))
        .text_color(ui::text_2())
        .hover(move |style| {
            style.bg(if close { gpui::rgb(0xc42b1c).into() } else { ui::control_hover() }).text_color(ui::text())
        })
        .window_control_area(area)
        .child(glyph)
}
