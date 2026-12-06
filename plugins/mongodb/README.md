The MongoDB plugin catalogues databases and collections, inferring each collection's schema from a sample of its documents and recording its indexes.

## Required permissions

The user needs read access to the databases to discover:

```javascript
db.createUser({
  user: "marmot_reader",
  pwd: "your-password",
  roles: [{ role: "read", db: "your_database" }]
})
```

To discover every database, grant `readAnyDatabase` instead.
