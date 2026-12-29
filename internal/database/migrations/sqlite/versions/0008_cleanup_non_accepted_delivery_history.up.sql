-- Written by hand. Plain SQL, run in one transaction.
-- Add -- ant:no-transaction above for statements that cannot run in one.

-- Delivery history only keeps accepted deliveries (decision 40 amendment).
DELETE FROM "delivery_attempts"
WHERE "status" IN ('ignored', 'duplicate', 'rejected', 'invalid', 'failed');

DELETE FROM "delivery_records"
WHERE "latest_status" IN ('ignored', 'duplicate', 'rejected', 'invalid', 'failed');
