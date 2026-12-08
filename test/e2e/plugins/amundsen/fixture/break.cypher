// Break: orders loses its pii tag.
MATCH (:Table {key: 'postgres://${P}.public/orders'})-[r:TAGGED_BY]->(:Tag {key: 'pii'}) DELETE r;
