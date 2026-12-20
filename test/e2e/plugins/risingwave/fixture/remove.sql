-- The removal step: one sink goes; its asset, its CONTAINS edge and its DEPENDS_ON edge from order_totals must go with it.
DROP SINK shop.order_totals_blackhole;
