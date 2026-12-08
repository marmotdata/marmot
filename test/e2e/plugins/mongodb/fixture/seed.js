// Databases, collections and a view the mongodb plugin test discovers. Run with mongosh --file inside the container. Integral numbers are stored as int32 by mongosh.
const shop = db.getSiblingDB("shop");
shop.createCollection("customers", {
  validator: { $jsonSchema: { bsonType: "object", required: ["name"], properties: { name: { bsonType: "string" } } } },
  validationLevel: "moderate",
  validationAction: "warn",
});
shop.customers.insertMany([{ _id: 1, name: "Ada" }, { _id: 2, name: "Grace" }, { _id: 3, name: "Linus" }]);
shop.createCollection("events", { capped: true, size: 1048576 });
shop.events.insertMany([{ _id: 1, type: "login" }, { _id: 2, type: "logout" }]);
shop.createView("customer_names", "customers", [{ $project: { name: 1 } }]);

const inventory = db.getSiblingDB("inventory");
inventory.stock.insertOne({ _id: 1, sku: "A-1", qty: 5 });
inventory.stock.createIndex({ sku: 1 }, { unique: true });
