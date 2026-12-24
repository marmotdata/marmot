---
title: Pages
description: Keep an answer from Ask Marmot as a page with its own address, edit it, refresh its figures and undo changes.
---

# Pages

A page keeps an answer from [Ask Marmot](ask-marmot.md): its text, its figures, charts and tables, and the queries behind them. Only you can see your pages. Opening one shows what was read last and never runs a query.

Pages need `pages:view` and `pages:manage`, which every built-in role has, and an [encryption key](Configure/index.md) on the server.

## Make a page

Select **Make a page** under an answer that rests on a query. Marmot runs the answer's queries again as you, keeps up to 1,000 rows of each and opens the page. One answer makes one page: once it exists, the button reads **Open the page**.

If a query can't run, Marmot says why and makes no page.

## Refresh and undo

The line under the title says when the figures were read. **Refresh** runs the page's queries again as you, up to 10 times an hour. When a query fails, the page stays as it was. When a single figure or a chart's total changed, the page says what it was: **320**, was 295 on 17 Dec.

Figures carry a unit when the catalog states one, in the column's name (`total_eur`) or its description ("Order total in EUR"). Without one, the page shows the plain number.

**Undo** takes back the last change, whether that was an edit or a refresh. Select it again to go further back. It goes back as far as the results that were read before the last ones.

## Edit

Select **Edit** to change the title or the text, add text, or move and remove parts. What a query covers, when it was read and the query itself always stay with its result. A result can't be changed.

## When the figures change

Text doesn't change with a refresh. When it gives a figure that the new results don't hold, the page hides it and says so. Select **Edit text** to put it right, and it shows again. Text you added yourself is never hidden: the figures that no longer hold are named under it. Text whose figures still match says which date it was written for.

The check covers figures. It doesn't notice a name or a date in the text that is out of date, or a small figure that also stands elsewhere in the results.

## Pages nobody opens

| After | What happens |
| --- | --- |
| 90 days without being opened | The page is archived and you get a notification. Open it to bring it back |
| 23 more days | You get a second notification, a week before it is deleted |
| 30 days in the archive | The page is deleted |

A page is only deleted when you were told a week before. If you switched off system notifications, it stays in the archive.

One person can keep 50 pages.

## Next steps

- [Ask Marmot](ask-marmot.md): what it can answer and how it checks its figures.
- [Query audit](query-audit.md): every query a page ran, with Marmot page as the client.
