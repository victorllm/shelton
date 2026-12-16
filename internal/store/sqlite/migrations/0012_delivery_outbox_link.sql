-- Schema version 12: durable correlation between turn deliveries and outbox rows.
ALTER TABLE gateway_outbox ADD COLUMN delivery_id TEXT NOT NULL DEFAULT '';
ALTER TABLE turn_deliveries ADD COLUMN outbox_id TEXT NOT NULL DEFAULT '';
CREATE INDEX gateway_outbox_delivery_idx ON gateway_outbox(delivery_id);
CREATE INDEX turn_deliveries_outbox_idx ON turn_deliveries(outbox_id);
