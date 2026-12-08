-- Seed data fiktif: satu outlet dengan dua tagihan belum dibayar @ Rp60.000.
-- Aman dijalankan berulang: semua data dikosongkan dulu, lalu diisi ulang.
-- PERINGATAN: menghapus semua transaksi. Jangan jalankan di database yang datanya ingin disimpan.

TRUNCATE status_conflicts, transaction_status_history, transactions, bills, outlets
    RESTART IDENTITY CASCADE;

INSERT INTO outlets (id, name, api_token) VALUES
    ('OUTLET-001', 'Outlet Uji', 'test-token-outlet-001');

INSERT INTO bills (id, outlet_id, amount) VALUES
    ('BILL-001', 'OUTLET-001', 60000),
    ('BILL-002', 'OUTLET-001', 60000);
