// Compiled inside the pinned netstack's test module. All packets stay in memory.
use tokio::time::{timeout, timeout_at, Instant as Clock};

const LOCAL: Ipv4Addr = Ipv4Addr::new(198, 18, 0, 1);
const REMOTE: Ipv4Addr = Ipv4Addr::new(198, 18, 0, 2);
const LIMIT: StdDuration = StdDuration::from_secs(5);

struct Link {
    stack: StackHandle,
    input: mpsc::Sender<Vec<u8>>,
    output: mpsc::Receiver<Vec<u8>>,
}

impl Link {
    fn new() -> Self {
        let (input, inbound) = mpsc::channel(256);
        let (outbound, output) = mpsc::channel(512);
        let stack = spawn("198.18.0.1", "fc00::1", 1400, inbound, outbound).unwrap();
        Self {
            stack,
            input,
            output,
        }
    }

    async fn connect(&mut self, port: u16) -> (TcpConn, u16, u32) {
        let stack = self.stack.clone();
        let open = tokio::spawn(async move {
            stack
                .open_tcp(SocketAddr::new(IpAddr::V4(REMOTE), port))
                .await
                .unwrap()
        });
        let deadline = Clock::now() + LIMIT;
        loop {
            let pkt = timeout_at(deadline, self.output.recv())
                .await
                .unwrap()
                .unwrap();
            let Some(seg) = parse_tcp(&pkt) else { continue };
            if seg.dst_port == port && seg.flags & 2 != 0 {
                let seq = seg.seq.wrapping_add(1);
                self.input
                    .send(build_tcp(
                        (REMOTE, port),
                        (LOCAL, seg.src_port),
                        5000,
                        seq,
                        0x12,
                    ))
                    .await
                    .unwrap();
                return (
                    timeout_at(deadline, open).await.unwrap().unwrap(),
                    seg.src_port,
                    seq,
                );
            }
        }
    }

    async fn probe(&mut self) {
        let (tcp, _, _) = self.connect(7001).await;
        let udp = self.stack.open_udp().await.unwrap();
        let deadline = Clock::now() + LIMIT;
        timeout_at(deadline, tcp.send(vec![91; 44]))
            .await
            .unwrap()
            .unwrap();
        timeout_at(
            deadline,
            udp.send_to("198.18.0.2:5300".parse().unwrap(), vec![1; 20]),
        )
        .await
        .unwrap()
        .unwrap();
        let (mut got_tcp, mut got_udp) = (false, false);
        while !(got_tcp && got_udp) {
            let pkt = timeout_at(deadline, self.output.recv())
                .await
                .expect("an unrelated stream blocked the shared queue")
                .unwrap();
            if let Some(seg) = parse_tcp(&pkt) {
                got_tcp |= seg.dst_port == 7001 && pkt.ends_with(&[91; 44]);
            }
            got_udp |= pkt[9] == 17 && pkt.ends_with(&[1; 20]);
        }
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn regionhop_stalled_upload_does_not_block_tcp_or_udp() {
    let mut link = Link::new();
    let (slow, _, _) = link.connect(7000).await;
    let (tx, _rx) = slow.into_split();
    // Fill exactly the socket buffer and its stream's pending allowance.
    // Withhold ACKs so the next write must wait throughout both probes.
    timeout(LIMIT, async {
        let mut left = tcp_tx_buf() + max_tcp_pending();
        while left != 0 {
            let n = left.min(16384);
            tx.send(vec![23; n]).await.unwrap();
            left -= n;
        }
    })
    .await
    .expect("failed to fill the upload window");
    let write = tx.send(vec![23; 16384]);
    tokio::pin!(write);
    let early = timeout(StdDuration::from_millis(30), &mut write).await;
    link.probe().await;
    assert!(early.is_err(), "over-budget send entered the shared queue");
    drop(link);
    assert!(timeout(LIMIT, write).await.unwrap().is_err());
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn regionhop_large_write_resumes_in_order_before_fin() {
    let mut link = Link::new();
    let (upload, port, seq) = link.connect(7000).await;
    let size = max_tcp_pending() + tcp_tx_buf() + 17777;
    let bytes: Vec<_> = (0..size).map(|i| (i % 251) as u8).collect();
    let data = bytes.clone();
    let write = tokio::spawn(async move {
        upload.send(data).await.unwrap();
        upload.close().await;
        upload
    });
    tokio::time::sleep(StdDuration::from_millis(80)).await;
    assert!(!write.is_finished());
    let deadline = Clock::now() + StdDuration::from_secs(20);
    let mut received = 0;
    loop {
        let pkt = timeout_at(deadline, link.output.recv())
            .await
            .expect("stuck after ACKs resumed")
            .unwrap();
        let Some(seg) = parse_tcp(&pkt) else { continue };
        if seg.dst_port != 7000 {
            continue;
        }
        let header = ((pkt[0] & 15) as usize) * 4;
        let body = &pkt[header + ((pkt[header + 12] >> 4) as usize) * 4..];
        let start = seg.seq.wrapping_sub(seq) as usize;
        assert!(start <= received);
        assert_eq!(body, &bytes[start..start + body.len()]);
        received = received.max(start + body.len());
        if seg.flags & 1 != 0 {
            assert_eq!(received, size);
            break;
        }
        if !body.is_empty() {
            link.input
                .send(build_tcp(
                    (REMOTE, 7000),
                    (LOCAL, port),
                    5001,
                    seq.wrapping_add(received as u32),
                    0x10,
                ))
                .await
                .unwrap();
        }
    }
    timeout_at(deadline, write).await.unwrap().unwrap();
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn regionhop_reset_releases_a_blocked_sender() {
    let mut link = Link::new();
    let (slow, port, seq) = link.connect(7000).await;
    let write = tokio::spawn(async move {
        slow.send(vec![17; max_tcp_pending() + tcp_tx_buf() + 100])
            .await
    });
    tokio::time::sleep(StdDuration::from_millis(100)).await;
    assert!(!write.is_finished());
    link.input
        .send(build_tcp((REMOTE, 7000), (LOCAL, port), 5001, seq, 0x14))
        .await
        .unwrap();
    assert!(timeout(LIMIT, write).await.unwrap().unwrap().is_err());
    link.probe().await;
}

#[tokio::test]
async fn regionhop_cancel_before_enqueue_restores_space() {
    let (channel, mut receiver) = mpsc::channel(1);
    let input = TcpInput {
        channel,
        space: Arc::new(Semaphore::new(8)),
    };
    input.write(7, vec![0; 3]).await.unwrap();
    // Shared channel full. A cancelled enqueue must return its reservation.
    assert!(
        timeout(StdDuration::from_millis(25), input.write(7, vec![1; 5]))
            .await
            .is_err()
    );
    assert_eq!(input.space.available_permits(), 5);
    assert!(matches!(receiver.recv().await,Some(DataIn::Tcp(7,data)) if data==[0;3]));
    drop(receiver);
    assert!(input.write(7, vec![1; 5]).await.is_err());
    assert_eq!(input.space.available_permits(), 5);
}
