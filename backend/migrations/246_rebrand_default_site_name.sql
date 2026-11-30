-- Rename the stock site brand. Custom site names are left unchanged.
UPDATE settings
SET value = 'Tesseract Tech',
    updated_at = NOW()
WHERE key = 'site_name'
  AND value IN ('Sub2API', 'sub2api');

UPDATE settings
SET value = 'Tesseract Tech',
    updated_at = NOW()
WHERE key IN ('payment_product_name_prefix', 'smtp_from_name')
  AND value IN ('Sub2API', 'sub2api');
