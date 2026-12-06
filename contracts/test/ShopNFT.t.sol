// SPDX-License-Identifier: Apache-2.0
pragma solidity ^0.8.24;

import {Test} from "forge-std/Test.sol";
import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";
import {IERC721Errors} from "@openzeppelin/contracts/interfaces/draft-IERC6093.sol";
import {ShopNFT} from "../src/ShopNFT.sol";

contract ShopNFTTest is Test {
    event Minted(uint256 indexed tokenId, bytes32 indexed paymentId, address indexed to, uint256 productId);

    string constant BASE_URI = "http://localhost:8082/v1/nfts/metadata/";

    ShopNFT nft;
    address shop = makeAddr("shop");
    address buyer = makeAddr("buyer");
    address other = makeAddr("other");

    function setUp() public {
        nft = new ShopNFT(shop, BASE_URI);
    }

    function _mint(address to, uint256 productId, bytes32 paymentId) internal returns (uint256) {
        vm.prank(shop);
        return nft.mint(to, productId, paymentId);
    }

    function test_Metadata() public view {
        assertEq(nft.name(), "Shop3 Receipt Stamp");
        assertEq(nft.symbol(), "STAMP");
        assertEq(nft.owner(), shop);
    }

    function test_SelectorsMatchWhatTheShopSends() public view {
        assertEq(ShopNFT.mint.selector, bytes4(0x1e458bee));
        assertEq(nft.tokenOfPayment.selector, bytes4(0xe9857305));
        assertEq(nft.productOf.selector, bytes4(0x4f4f6576));
    }

    function test_Mint_DeliversTokenAndRecordsPayment() public {
        vm.expectEmit(true, true, true, true, address(nft));
        emit Minted(1, keccak256("pay-1"), buyer, 7);
        uint256 id = _mint(buyer, 7, keccak256("pay-1"));

        assertEq(id, 1);
        assertEq(nft.ownerOf(1), buyer);
        assertEq(nft.productOf(1), 7);
        assertEq(nft.tokenOfPayment(keccak256("pay-1")), 1);
        assertEq(nft.balanceOf(buyer), 1);
    }

    function test_Mint_IdsAreSequentialFromOne() public {
        assertEq(_mint(buyer, 1, keccak256("a")), 1);
        assertEq(_mint(other, 2, keccak256("b")), 2);
        assertEq(nft.tokenOfPayment(keccak256("unpaid")), 0, "zero means not minted");
    }

    function test_TokenURI_IsBaseThenTokenId() public {
        _mint(buyer, 7, keccak256("pay-1"));
        assertEq(nft.tokenURI(1), string.concat(BASE_URI, "1"));
    }

    function test_P2_RevertWhen_PaymentIdReused() public {
        bytes32 payment = keccak256("pay-1");
        _mint(buyer, 7, payment);

        vm.startPrank(shop);
        vm.expectRevert(abi.encodeWithSelector(ShopNFT.PaymentAlreadyMinted.selector, payment));
        nft.mint(buyer, 7, payment);
        vm.expectRevert(abi.encodeWithSelector(ShopNFT.PaymentAlreadyMinted.selector, payment));
        nft.mint(other, 8, payment);
        vm.stopPrank();

        assertEq(nft.balanceOf(buyer), 1);
        assertEq(nft.balanceOf(other), 0);
        assertEq(nft.tokenOfPayment(payment), 1);
        assertEq(nft.nextTokenId(), 2, "a refused mint must not use an id");
    }

    function testFuzz_P2_OnePaymentMintsOnce(bytes32 payment, uint256 productA, uint256 productB, uint8 attempts)
        public
    {
        _mint(buyer, productA, payment);
        for (uint256 i = 0; i < attempts; i++) {
            vm.prank(shop);
            vm.expectRevert(abi.encodeWithSelector(ShopNFT.PaymentAlreadyMinted.selector, payment));
            nft.mint(i % 2 == 0 ? buyer : other, productB, payment);
        }
        assertEq(nft.balanceOf(buyer), 1);
        assertEq(nft.balanceOf(other), 0);
        assertEq(nft.productOf(1), productA);
    }

    function test_RevertWhen_StrangerMints() public {
        vm.prank(other);
        vm.expectRevert(abi.encodeWithSelector(Ownable.OwnableUnauthorizedAccount.selector, other));
        nft.mint(other, 1, keccak256("pay-1"));
        assertEq(nft.tokenOfPayment(keccak256("pay-1")), 0);
    }

    function test_RevertWhen_MintToZeroAddress() public {
        vm.prank(shop);
        vm.expectRevert(abi.encodeWithSelector(IERC721Errors.ERC721InvalidReceiver.selector, address(0)));
        nft.mint(address(0), 1, keccak256("pay-1"));
        assertEq(nft.tokenOfPayment(keccak256("pay-1")), 0, "the payment stays unspent");
    }

    // _mint, not _safeMint: a delivery address that is a contract must not be able to block a paid order.
    function test_Mint_ToContractWithoutReceiverHook() public {
        address plain = address(new Hookless());
        uint256 id = _mint(plain, 1, keccak256("pay-1"));
        assertEq(nft.ownerOf(id), plain);
    }

    function test_RevertWhen_DeployedWithZeroOwner() public {
        vm.expectRevert(abi.encodeWithSelector(Ownable.OwnableInvalidOwner.selector, address(0)));
        new ShopNFT(address(0), BASE_URI);
    }
}

contract Hookless {}
