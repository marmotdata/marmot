---
title: Pages
description: Keep an answer from Ask Marmot as a page with its own address, edit it, refresh its figures and share it with colleagues or with people outside Marmot.
---

# Pages

A page keeps an answer from [Ask Marmot](ask-marmot.md): its text, its figures, charts and tables, and the queries behind them. Only you can see a page until you share it. Opening one shows what was read last and never runs a query.

Pages need `pages:view` and `pages:manage`, which every built-in role has, and an [encryption key](Configure/index.md) on the server.

## Make a page

Select **Make a page** under an answer that rests on a query. Marmot runs the answer's queries again as you, keeps up to 1,000 rows of each and opens the page. One answer makes one page: once it exists, the button reads **Open the page**.

If a query can't run, Marmot says why and makes no page. When it is one the chat folds as an earlier query, the page is made without it and says which result is missing. **Refresh** tries it again.

## Refresh and undo

The line under the title says when the figures were read. **Refresh** runs the page's queries again as you, up to 10 times an hour. When a query fails, its last result stays, with when it was read and why it isn't newer. When all of them fail, the page stays as it was. When a single figure or a chart's total changed, the page says what it was: **320**, was 295 on 17 Dec.

Figures carry a unit when the catalog states one, in the column's name (`total_eur`) or its description ("Order total in EUR"). When the name or the description leaves a doubt, the page shows the plain number.

**Undo** takes back the last change, whether that was an edit or a refresh. Select it again to go further back. It goes back as far as the results that were read before the last ones.

## Edit

Select **Edit** to change the title or the text, add text, or move and remove parts. What a query covers, when it was read and the query itself always stay with its result. A result can't be changed, but you can give its figure or chart a unit, such as `EUR` or `kg`, or take away a wrong one. Your unit stays when you refresh.

## When the figures change

Text doesn't change with a refresh. When it gives a figure that the new results don't hold, the page hides it and says so. Select **Edit text** to put it right, and it shows again. Text you added yourself is never hidden: the figures that no longer hold are named under it. Text whose figures still match says which date it was written for.

The check covers figures. It doesn't notice a name or a date in the text that is out of date, or a small figure that also stands elsewhere in the results.

## Share with colleagues

Select **Share** and pick a person or a team. The page is shared at once and its link is copied. They find it on **Pages** under **Shared with you**, always see the latest figures and can't change anything. Remove them in the same place to end it.

What someone sees depends on whether they may [query the data](Configure/access-control.md) on the page themselves:

| They | They see |
| --- | --- |
| May query the data | The page and the queries behind it |
| May not query the data | The page without its queries, but with what they cover, if whoever shared it had `pages:share`. Otherwise nothing |

Only administrators have `pages:share` at first. Marmot checks access every time someone opens a page. A page whose data you may no longer query is closed to you, but you can still delete it. Colleagues you shared it with keep seeing it until you delete it or an administrator stops the sharing.

When Marmot finds that a page may show sensitive data, the dialog says so and names the reason. It also says when nobody sees some of the text, because it [gives figures the page no longer holds](#when-the-figures-change).

## Share with people outside Marmot

A link opens one page for anyone who has it, without signing in. Links are off until an administrator with `users:manage` switches on **Links for people outside Marmot** in **Settings → Pages**. Then anyone who may query the data on their page can make one:

1. Select **Share** on the page.
2. Under **People outside Marmot**, choose 7 or 30 days.
3. Select **Make link**. The link is copied. Marmot can't show it again.

Whoever opens the link sees the title, the text without its links, the figures, charts and tables, what they cover, when they were read and your name. They don't see queries, the names of data sources or anything else in Marmot. The cells of a table are shown as they are, so look through them before you make a link.

A link only works for a page without sensitive data. Marmot checks the [catalog](assets.md) when you make the link and each time it is opened: the tables it reads have to be in the catalog, and what the page shows may not be sensitive. A page with a missing result gets no link. If that changes, a column it uses is renamed or removed there, or the data source is closed to queries, the link stops opening the page. **Share** then says why.

A count can be about one person. A page gets no link when one of its queries picks rows by a sensitive column, such as `receiver = 'Ana Ruiz'`, or by any column of a table marked as sensitive. A total of all rows can have one, and so can a count by whole days alone, such as this month's, unless the date itself is marked. A count by days that also looks at another column of such a table, such as how many different customers came this month, gets none.

A tag or glossary term such as `internal` or `Internal use only` on a table, or on a column the page uses, also stops the link. So does a term that has such a tag itself. Sharing with colleagues stays possible.

A page has one link at a time. If you lose it, open **Share** and select **New link**: the new one lasts as long as the old one did, and the old one stops opening the page. **End link** ends it without a new one.

## Give pages your look

An administrator with `users:manage` sets one look for every page, also for pages opened by a link:

1. Open **Settings → Pages**. Marmot fills in your website when it can tell it from its own address or from your email address.
2. Select **Show preview**. Marmot reads your logo, main colour and font from the website and shows a page with them.
3. Select **Save**. Every page has the new look the next time it is opened.

If something isn't right, select **Adjust** to change the logo, colour or font. For a look that is saved, **Change** opens the same fields and **Remove** goes back to Marmot's own look.

Without a website there are two other ways:

- **Or choose your logo**, or drop the file on the page. Marmot takes the main colour from it. A black, white or grey logo keeps Marmot's colour.
- **Set it yourself** to choose the logo, colour and font one by one.

A logo can be a PNG, JPEG, WebP, GIF or SVG file. When the website's logo is an SVG that Marmot can't use, it takes the site's icon instead. Any colour works: text and charts use the nearest shade that can be read, and the line above the page has the colour as you chose it.

**Sans** and **Mono** come with Marmot. **Serif** is one the reader's device has.

Marmot reads the web page from its server, so it has to be a page that anyone on the internet can open, on port 80 or 443. It takes an SVG only when it is plain shapes: for another one, save the logo on your computer and choose the file.

## See and stop what is shared

**Settings → Pages** lists every page that is shared, with whom and when its link ends. Pages nobody shared are not listed. **Stop sharing** ends the page's shares and its link. Switching off links for people outside Marmot ends all of them, also after you switch them on again.

## Pages nobody opens

| After | What happens |
| --- | --- |
| 90 days without being opened | The page is archived and you get a notification. It comes back when you or a colleague opens it |
| 23 more days | You get a second notification, a week before it is deleted |
| 30 days in the archive | The page is deleted |

A page is only deleted when you were told a week before. If you switched off system notifications, it stays in the archive.

One person can keep 50 pages.

## Next steps

- [Ask Marmot](ask-marmot.md): what it can answer and how it checks its figures.
- [Query audit](query-audit.md): every query a page ran, with Marmot page as the client.
