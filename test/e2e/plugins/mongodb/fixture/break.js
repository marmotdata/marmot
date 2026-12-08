// Break step: one more customer.
db.getSiblingDB("shop").customers.insertOne({ _id: 4, name: "Barbara" });
