# Dashboard guide

| Page | Use it to |
| --- | --- |
| **Live** | Watch feed health and new matches. Pause, filter, sort by profit, and set up sound or desktop alerts. |
| **Watches** | Create, preview and switch watches. Manage alert channels, muted sellers and keywords, and polling speed. |
| **Search** | Search any market and see the price spread of the results. |
| **Deals** | Keep listings you are considering, with target price and expected profit. |
| **Inventory** | Track stock, cost and how long each item has been listed. |
| **Orders** | Record sales, postage and tracking, and see profit per order. |
| **Inbox** | Read and answer messages, judge offers and read reviews. Messages and reviews need the extension. |
| **Analytics** | See profit over time, slow stock, and which watches pay off. |
| **Tools** | Set up the extension, export data, run queued actions, and look up API details. |

## Keyboard shortcuts

| Key | Action |
| --- | --- |
| <kbd>Ctrl</kbd> <kbd>K</kbd> | Search or jump to anything |
| <kbd>1</kbd> to <kbd>9</kbd> | Switch page |
| <kbd>/</kbd> | Filter the stream |
| <kbd>p</kbd> | Pause or resume |
| <kbd>j</kbd> <kbd>k</kbd> | Next or previous listing |
| <kbd>o</kbd> | Open on Vinted |
| <kbd>c</kbd> | Check price and profit |
| <kbd>s</kbd> | Save deal |
| <kbd>m</kbd> | Mute seller |
| <kbd>t</kbd> | Switch theme |
| <kbd>?</kbd> | Show this list |

## How money is worked out

- **Cost of a deal** is your own target price if you set one, otherwise the total including buyer protection, otherwise the listed price.
- **Profit on an order** is sale price, minus postage you paid, minus what the item cost you. Vinted charges private sellers no fee.
- **Similar listings** are asking prices, not sales. Treat the median as a ceiling rather than a promise.
- **Analytics never adds different currencies together.** It reports in the currency most of your orders use and tells you how many others it left out.

## Browser extension

The extension is optional. It lets the dashboard use your own logged-in Vinted tab to sync your wardrobe, sales, messages and reviews, and it can turn the search you are looking at into a watch.

1. Download it from **Tools** and unzip it, or use the [`extension/`](../extension) folder.
2. Open `chrome://extensions` and turn on **Developer mode**.
3. Choose **Load unpacked** and pick the folder.
4. Log in to Vinted in another tab, then press **Connect account** in **Tools**.

Requests run inside your Vinted tab and go only to Vinted. Cookies are never read, and no login data is sent to the dashboard or stored. Only a fixed list of Vinted paths is allowed; bumping, following and login token endpoints are blocked.

Actions you queue while no Vinted tab is open wait in **Tools** until you run them.

Drafts from watches and AI agents wait there too:

- **Approve** moves a draft into the queue. **Run all** sends it.
- **Open listing** is for offers on new listings. Send the offer on Vinted, then press **Mark done**.

## Your data

Deals, inventory and orders are saved to the file set by `web_ui.data_path` or `-hub-data`. **Tools** has CSV exports for spreadsheets and a full JSON backup. To restore a backup, stop the program and start it with `-hub-data` pointing at that file.

## Security

- There is no login by default. The dashboard listens on `127.0.0.1`, so only your computer can reach it.
- Before listening on any other address, set a [token](http-api.md#token) and put HTTPS in front.
- Changes sent from other websites are refused. The extension can only reach `/api/ext/*`.
- Pages load no outside scripts, fonts or styles. The only outside requests your browser makes are for listing photos from Vinted.
- Stored secrets are masked in the dashboard and removed from logs.
